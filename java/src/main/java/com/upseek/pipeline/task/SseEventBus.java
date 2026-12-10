package com.upseek.pipeline.task;

import io.micrometer.core.instrument.Gauge;
import io.micrometer.core.instrument.MeterRegistry;
import jakarta.annotation.PostConstruct;
import jakarta.annotation.PreDestroy;
import java.nio.charset.StandardCharsets;
import java.util.Set;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.context.event.ContextClosedEvent;
import org.springframework.context.event.EventListener;
import org.springframework.data.redis.connection.Message;
import org.springframework.data.redis.connection.MessageListener;
import org.springframework.data.redis.connection.SubscriptionListener;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.listener.ChannelTopic;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.stereotype.Service;

/**
 * Multi-instance SSE notification hub backed by {@code redis-core} Pub/Sub
 * ({@code upseek:events:video}). Subscribers receive one coalesced wake-up signal
 * per burst and re-read authoritative MySQL state.
 */
@Service
public class SseEventBus {

    public static final String CHANNEL = "upseek:events:video";
    private static final Logger log = LoggerFactory.getLogger(SseEventBus.class);

    public record Subscription(BlockingQueue<Boolean> signals, Runnable cancel) implements AutoCloseable {
        @Override
        public void close() {
            cancel.run();
        }
    }

    private final StringRedisTemplate coreRedis;
    private final ObjectProvider<RedisMessageListenerContainer> pubSubProvider;
    private final ObjectProvider<MeterRegistry> meterRegistryProvider;
    private final ConcurrentHashMap<Long, Set<BlockingQueue<Boolean>>> subs = new ConcurrentHashMap<>();
    private final AtomicInteger activeConnections = new AtomicInteger(0);
    private final AtomicBoolean subscribedOnce = new AtomicBoolean(false);
    private final PubSubListener listener;
    private volatile boolean shuttingDown = false;

    public SseEventBus(
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            @Qualifier("coreRedisPubSubContainer") ObjectProvider<RedisMessageListenerContainer> pubSubProvider,
            ObjectProvider<MeterRegistry> meterRegistryProvider) {
        this.coreRedis = coreRedis;
        this.pubSubProvider = pubSubProvider;
        this.meterRegistryProvider = meterRegistryProvider;
        this.listener = new PubSubListener();
    }

    @PostConstruct
    void start() {
        RedisMessageListenerContainer container = pubSubProvider != null ? pubSubProvider.getIfAvailable() : null;
        if (container != null) {
            container.addMessageListener(listener, new ChannelTopic(CHANNEL));
        }
        MeterRegistry meters = meterRegistryProvider != null ? meterRegistryProvider.getIfAvailable() : null;
        if (meters != null) {
            Gauge.builder("upseek.sse.active.connections", activeConnections, AtomicInteger::get)
                    .description("Current number of open SSE client connections.")
                    .register(meters);
        }
    }

    /**
     * Runs at the start of Spring context close (before Tomcat's
     * {@code WebServerGracefulShutdownLifecycle} waits up to 15s for open HTTP
     * requests) so long-lived SSE streams exit immediately while normal write
     * requests still drain gracefully.
     */
    @EventListener(ContextClosedEvent.class)
    public void onContextClosed() {
        beginShutdown();
    }

    @PreDestroy
    void stop() {
        beginShutdown();
        RedisMessageListenerContainer container = pubSubProvider != null ? pubSubProvider.getIfAvailable() : null;
        if (container != null) {
            container.removeMessageListener(listener);
        }
    }

    public void beginShutdown() {
        shuttingDown = true;
        for (Set<BlockingQueue<Boolean>> set : subs.values()) {
            for (BlockingQueue<Boolean> q : set) {
                q.offer(Boolean.FALSE);
            }
        }
    }

    public boolean isShuttingDown() {
        return shuttingDown;
    }

    public Subscription subscribe(long videoId) {
        BlockingQueue<Boolean> q = new ArrayBlockingQueue<>(1);
        subs.compute(videoId, (k, set) -> {
            Set<BlockingQueue<Boolean>> target = set == null ? ConcurrentHashMap.newKeySet() : set;
            target.add(q);
            return target;
        });
        activeConnections.incrementAndGet();
        MeterRegistry meters = meterRegistryProvider != null ? meterRegistryProvider.getIfAvailable() : null;
        if (meters != null) {
            meters.counter("upseek.sse.connections").increment();
        }
        AtomicBoolean closed = new AtomicBoolean(false);
        return new Subscription(q, () -> {
            if (!closed.compareAndSet(false, true)) {
                return;
            }
            activeConnections.decrementAndGet();
            subs.computeIfPresent(videoId, (k, set) -> {
                set.remove(q);
                return set.isEmpty() ? null : set;
            });
        });
    }

    public int activeConnectionCount() {
        return activeConnections.get();
    }

    public void publish(long videoId) {
        boolean sentViaRedis = false;
        if (coreRedis != null) {
            try {
                coreRedis.convertAndSend(CHANNEL, String.valueOf(videoId));
                sentViaRedis = true;
            } catch (Exception e) {
                log.debug("sse pubsub publish failed video={} err={}", videoId, e.getMessage());
            }
        }
        if (!sentViaRedis) {
            fanOutLocal(videoId);
        }
    }

    private void onRedisMessage(Message message, byte[] pattern) {
        if (message == null || message.getBody() == null) {
            return;
        }
        try {
            long videoId = Long.parseLong(new String(message.getBody(), StandardCharsets.UTF_8).trim());
            fanOutLocal(videoId);
        } catch (NumberFormatException ignored) {
            // ignore malformed payload
        }
    }

    void fanOutLocal(long videoId) {
        if (videoId != 0L) {
            Set<BlockingQueue<Boolean>> perVideo = subs.get(videoId);
            if (perVideo != null) {
                for (BlockingQueue<Boolean> q : perVideo) {
                    q.offer(Boolean.TRUE);
                }
            }
        }
        Set<BlockingQueue<Boolean>> global = subs.get(0L);
        if (global != null) {
            for (BlockingQueue<Boolean> q : global) {
                q.offer(Boolean.TRUE);
            }
        }
    }

    /**
     * Invoked by Spring Data Redis {@link SubscriptionListener} whenever Redis
     * confirms {@code SUBSCRIBE} on {@value #CHANNEL}. The initial subscription
     * sets the latch; every subsequent confirmation indicates a Pub/Sub
     * reconnection and wakes all local SSE subscribers to self-heal missed events.
     */
    public void onChannelSubscribed() {
        if (!subscribedOnce.compareAndSet(false, true)) {
            MeterRegistry meters = meterRegistryProvider != null ? meterRegistryProvider.getIfAvailable() : null;
            if (meters != null) {
                meters.counter("upseek.pubsub.reconnects", "channel", CHANNEL).increment();
            }
            log.info("sse pubsub reconnected, waking all local subscribers channel={}", CHANNEL);
            wakeAllLocal();
        }
    }

    /**
     * Signals every registered local SSE subscriber to re-read authoritative MySQL state
     * after a Redis Pub/Sub reconnection.
     */
    public void wakeAllLocal() {
        for (Set<BlockingQueue<Boolean>> set : subs.values()) {
            for (BlockingQueue<Boolean> q : set) {
                q.offer(Boolean.TRUE);
            }
        }
    }

    private final class PubSubListener implements MessageListener, SubscriptionListener {
        @Override
        public void onMessage(Message message, byte[] pattern) {
            onRedisMessage(message, pattern);
        }

        @Override
        public void onChannelSubscribed(byte[] channel, long count) {
            SseEventBus.this.onChannelSubscribed();
        }
    }
}
