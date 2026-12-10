package com.upseek.pipeline.orchestrator;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UpseekProperties;
import com.upseek.pipeline.mq.MqMessages;
import com.upseek.pipeline.mq.MqMessages.DoneMessage;
import com.upseek.pipeline.mq.MqMessages.EventMessage;
import com.upseek.pipeline.mq.RocketMqPublisher;
import jakarta.annotation.PreDestroy;
import java.nio.ByteBuffer;
import java.time.Duration;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import org.apache.rocketmq.client.apis.ClientConfiguration;
import org.apache.rocketmq.client.apis.ClientServiceProvider;
import org.apache.rocketmq.client.apis.consumer.FilterExpression;
import org.apache.rocketmq.client.apis.consumer.FilterExpressionType;
import org.apache.rocketmq.client.apis.consumer.SimpleConsumer;
import org.apache.rocketmq.client.apis.message.MessageView;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.stereotype.Component;

/**
 * RocketMQ 5.2 orchestrator consumers running on JDK 21 Virtual Threads:
 * 1. {@code CG_GO_ORCH} on {@code UPSEEK_INGEST_TASK} ({@code TASK_DONE||TASK_EVENT})
 *    with 2m invisible lease + 20s renewal during long settlements.
 * 2. {@code CG_GO_DLQ} on all 7 {@code %DLQ%} dead-letter topics.
 * Master NEVER consumes the 6 compute worker queues.
 */
@Component
public class RocketMqOrchConsumer {

    private static final Duration ORCH_LEASE = Duration.ofMinutes(2);
    private static final Duration RENEWAL_INTERVAL = Duration.ofSeconds(20);
    private static final Logger log = LoggerFactory.getLogger(RocketMqOrchConsumer.class);

    private final UpseekProperties props;
    private final OrchestratorService orchestrator;
    private final ObjectMapper mapper;
    private final boolean enabled;
    private final AtomicBoolean running = new AtomicBoolean(false);
    private final ScheduledExecutorService leaseRenewer = Executors.newSingleThreadScheduledExecutor(r -> {
        Thread t = new Thread(r, "mq-orch-lease-renew");
        t.setDaemon(true);
        return t;
    });
    private Thread orchThread;
    private Thread dlqThread;

    public RocketMqOrchConsumer(
            UpseekProperties props,
            OrchestratorService orchestrator,
            ObjectMapper mapper,
            @Value("${upseek.mq.consumer-enabled:true}") boolean enabled) {
        this.props = props;
        this.orchestrator = orchestrator;
        this.mapper = mapper;
        this.enabled = enabled;
    }

    @EventListener(ApplicationReadyEvent.class)
    public void start() {
        if (!enabled || !running.compareAndSet(false, true)) {
            return;
        }
        orchThread = Thread.ofVirtual().name("mq-orch-consumer").start(this::runOrchLoop);
        dlqThread = Thread.ofVirtual().name("mq-dlq-consumer").start(this::runDlqLoop);
    }

    @PreDestroy
    public void stop() {
        running.set(false);
        if (orchThread != null) {
            orchThread.interrupt();
        }
        if (dlqThread != null) {
            dlqThread.interrupt();
        }
        leaseRenewer.shutdownNow();
    }

    private void runOrchLoop() {
        String filter = MqMessages.TAG_DONE + "||" + MqMessages.TAG_EVENT;
        while (running.get()) {
            consumeOrchOnce(filter);
            sleepQuietly(Duration.ofSeconds(5));
        }
    }

    private void consumeOrchOnce(String filter) {
        ClientServiceProvider provider = ClientServiceProvider.loadService();
        ClientConfiguration cfg = RocketMqPublisher.buildClientConfig(props.getMq());
        try (SimpleConsumer consumer = provider.newSimpleConsumerBuilder()
                .setClientConfiguration(cfg)
                .setConsumerGroup(MqMessages.GROUP_ORCH)
                .setAwaitDuration(Duration.ofSeconds(10))
                .setSubscriptionExpressions(Map.of(
                        MqMessages.TOPIC, new FilterExpression(filter, FilterExpressionType.TAG)))
                .build()) {
            log.info("mq orch consumer started group={} filter={}", MqMessages.GROUP_ORCH, filter);
            while (running.get()) {
                List<MessageView> views;
                try {
                    views = consumer.receive(4, ORCH_LEASE);
                } catch (Exception e) {
                    if (running.get()) {
                        log.debug("mq orch receive transient error: {}", e.getMessage());
                        sleepQuietly(Duration.ofSeconds(1));
                    }
                    continue;
                }
                if (views.isEmpty()) {
                    continue;
                }
                Set<MessageView> pending = ConcurrentHashMap.newKeySet();
                pending.addAll(views);
                ScheduledFuture<?> renewer = scheduleBatchLeaseRenewal(consumer, pending);
                try {
                    for (MessageView mv : views) {
                        boolean ok = handleOrchMessage(mv.getTag().orElse(""), readBody(mv.getBody()));
                        pending.remove(mv);
                        if (ok) {
                            try {
                                consumer.ack(mv);
                            } catch (Exception e) {
                                log.warn("mq orch ack failed: {}", e.getMessage());
                            }
                        }
                    }
                } finally {
                    renewer.cancel(false);
                }
            }
        } catch (Exception e) {
            if (running.get()) {
                log.warn("mq orch consumer loop error: {}", e.getMessage());
            }
        }
    }

    boolean handleOrchMessage(String tag, byte[] body) {
        if (MqMessages.TAG_EVENT.equals(tag)) {
            try {
                EventMessage evt = mapper.readValue(body, EventMessage.class);
                orchestrator.handleEvent(evt);
            } catch (Exception e) {
                log.warn("mq event handler failed (acked best-effort): {}", e.getMessage());
            }
            return true;
        }
        DoneMessage dm;
        try {
            dm = mapper.readValue(body, DoneMessage.class);
        } catch (Exception e) {
            log.error("mq done message discarded (malformed json) body_len={} err={}", body.length, e.getMessage());
            return true;
        }
        if (dm.taskId() <= 0) {
            log.error("mq done message discarded (no task_id) body_len={}", body.length);
            return true;
        }
        try {
            orchestrator.close(dm);
            return true;
        } catch (Exception e) {
            log.error("mq orch close failed, left unacked task_id={} type={} err={}",
                    dm.taskId(), dm.taskType(), e.getMessage());
            return false;
        }
    }

    private void runDlqLoop() {
        while (running.get()) {
            consumeDlqOnce();
            sleepQuietly(Duration.ofMinutes(1));
        }
    }

    private void consumeDlqOnce() {
        ClientServiceProvider provider = ClientServiceProvider.loadService();
        ClientConfiguration cfg = RocketMqPublisher.buildClientConfig(props.getMq());
        Map<String, FilterExpression> topics = new LinkedHashMap<>();
        for (String topic : MqMessages.dlqTopics()) {
            topics.put(topic, FilterExpression.SUB_ALL);
        }
        try (SimpleConsumer consumer = provider.newSimpleConsumerBuilder()
                .setClientConfiguration(cfg)
                .setConsumerGroup(MqMessages.GROUP_DLQ)
                .setAwaitDuration(Duration.ofSeconds(10))
                .setSubscriptionExpressions(topics)
                .build()) {
            log.info("mq dlq consumer started topics={}", topics.size());
            while (running.get()) {
                List<MessageView> views;
                try {
                    views = consumer.receive(1, ORCH_LEASE);
                } catch (Exception e) {
                    if (running.get()) {
                        log.debug("mq dlq receive transient error: {}", e.getMessage());
                        sleepQuietly(Duration.ofSeconds(1));
                    }
                    continue;
                }
                for (MessageView mv : views) {
                    if (handleDeadLetter(readBody(mv.getBody()))) {
                        try {
                            consumer.ack(mv);
                        } catch (Exception e) {
                            log.warn("mq dlq ack failed: {}", e.getMessage());
                        }
                    }
                }
            }
        } catch (Exception e) {
            if (running.get()) {
                log.warn("mq dlq consumer loop error: {}", e.getMessage());
            }
        }
    }

    boolean handleDeadLetter(byte[] body) {
        JsonNode node;
        try {
            node = mapper.readTree(body);
        } catch (Exception e) {
            log.error("mq dead letter discarded (malformed json) body_len={}", body.length);
            return true;
        }
        String kind = node.path("kind").asText("");
        long taskId = node.path("task_id").asLong(0L);
        long dispatchGen = node.path("dispatch_gen").asLong(0L);
        if (!kind.isEmpty()) {
            log.warn("mq telemetry dead letter ignored task_id={} kind={}", taskId, kind);
            return true;
        }
        if (taskId <= 0) {
            log.error("mq dead letter discarded (no task_id) body_len={}", body.length);
            return true;
        }
        try {
            orchestrator.failTaskWithGen(taskId, dispatchGen, "dead_letter");
            return true;
        } catch (Exception e) {
            log.error("mq dlq failTaskWithGen failed task_id={} err={}", taskId, e.getMessage());
            return false;
        }
    }

    private ScheduledFuture<?> scheduleBatchLeaseRenewal(SimpleConsumer consumer, Set<MessageView> pending) {
        return leaseRenewer.scheduleAtFixedRate(
                () -> {
                    for (MessageView mv : pending) {
                        try {
                            consumer.changeInvisibleDuration(mv, ORCH_LEASE);
                        } catch (Exception e) {
                            log.debug("mq orch lease renew failed: {}", e.getMessage());
                        }
                    }
                },
                RENEWAL_INTERVAL.toSeconds(),
                RENEWAL_INTERVAL.toSeconds(),
                TimeUnit.SECONDS);
    }

    private static byte[] readBody(ByteBuffer bb) {
        ByteBuffer dup = bb.asReadOnlyBuffer();
        byte[] bytes = new byte[dup.remaining()];
        dup.get(bytes);
        return bytes;
    }

    private static void sleepQuietly(Duration d) {
        try {
            Thread.sleep(d);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }
}
