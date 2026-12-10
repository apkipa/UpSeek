package com.upseek.pipeline.task;

import jakarta.annotation.PostConstruct;
import jakarta.annotation.PreDestroy;
import java.nio.charset.StandardCharsets;
import java.util.Set;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.ConcurrentHashMap;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.connection.Message;
import org.springframework.data.redis.connection.MessageListener;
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
    private final ConcurrentHashMap<Long, Set<BlockingQueue<Boolean>>> subs = new ConcurrentHashMap<>();
    private final MessageListener listener;
    private volatile boolean shuttingDown = false;

    public SseEventBus(
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            @Qualifier("coreRedisPubSubContainer") ObjectProvider<RedisMessageListenerContainer> pubSubProvider) {
        this.coreRedis = coreRedis;
        this.pubSubProvider = pubSubProvider;
        this.listener = this::onRedisMessage;
    }

    @PostConstruct
    void start() {
        RedisMessageListenerContainer container = pubSubProvider.getIfAvailable();
        if (container != null) {
            container.addMessageListener(listener, new ChannelTopic(CHANNEL));
        }
    }

    @PreDestroy
    void stop() {
        shuttingDown = true;
        RedisMessageListenerContainer container = pubSubProvider.getIfAvailable();
        if (container != null) {
            container.removeMessageListener(listener);
        }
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
        return new Subscription(q, () -> subs.computeIfPresent(videoId, (k, set) -> {
            set.remove(q);
            return set.isEmpty() ? null : set;
        }));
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
}
