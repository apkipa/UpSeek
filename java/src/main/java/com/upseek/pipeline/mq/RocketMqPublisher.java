package com.upseek.pipeline.mq;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UpseekProperties;
import com.upseek.pipeline.mq.MqMessages.DoneMessage;
import com.upseek.pipeline.mq.MqMessages.EventMessage;
import com.upseek.pipeline.mq.MqMessages.WorkMessage;
import jakarta.annotation.PreDestroy;
import java.time.Duration;
import org.apache.rocketmq.client.apis.ClientConfiguration;
import org.apache.rocketmq.client.apis.ClientConfigurationBuilder;
import org.apache.rocketmq.client.apis.ClientServiceProvider;
import org.apache.rocketmq.client.apis.StaticSessionCredentialsProvider;
import org.apache.rocketmq.client.apis.message.MessageBuilder;
import org.apache.rocketmq.client.apis.producer.Producer;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.stereotype.Service;

/**
 * RocketMQ 5.2 gRPC producer sending work assignments to Go Workers on
 * {@code UPSEEK_INGEST_TASK} / {@code UPSEEK_RETRY_TASK}.
 */
@Service
public class RocketMqPublisher implements MqPublisher {

    private static final Logger log = LoggerFactory.getLogger(RocketMqPublisher.class);

    private final UpseekProperties props;
    private final ObjectMapper mapper;
    private final ClientServiceProvider provider = ClientServiceProvider.loadService();
    private volatile Producer producer;

    public RocketMqPublisher(UpseekProperties props, ObjectMapper mapper) {
        this.props = props;
        this.mapper = mapper;
    }

    @Override
    public void publishWork(WorkMessage msg) {
        String tag = MqMessages.tagForType(msg.taskType());
        if (tag.isEmpty()) {
            throw new IllegalArgumentException("unknown task_type " + msg.taskType());
        }
        send(MqMessages.TOPIC, tag, msg, msg.videoItemId() + ":" + tag, null);
    }

    @Override
    public void publishWorkDelayed(WorkMessage msg, Duration delay) {
        String tag = MqMessages.tagForType(msg.taskType());
        if (tag.isEmpty()) {
            throw new IllegalArgumentException("unknown task_type " + msg.taskType());
        }
        send(MqMessages.RETRY_TOPIC, tag, msg, msg.videoItemId() + ":" + tag, delay);
    }

    @Override
    public void publishEvent(EventMessage msg) {
        send(MqMessages.TOPIC, MqMessages.TAG_EVENT, msg, msg.videoItemId() + ":" + msg.taskType(), null);
    }

    @Override
    public void publishDone(DoneMessage msg) {
        send(MqMessages.TOPIC, MqMessages.TAG_DONE, msg, msg.videoItemId() + ":" + msg.taskType(), null);
    }

    private void send(String topic, String tag, Object payload, String key, Duration delay) {
        try {
            byte[] body = mapper.writeValueAsBytes(payload);
            MessageBuilder mb = provider.newMessageBuilder()
                    .setTopic(topic)
                    .setTag(tag)
                    .setBody(body);
            if (key != null && !key.isEmpty()) {
                mb.setKeys(key);
            }
            if (delay != null && !delay.isZero() && !delay.isNegative()) {
                mb.setDeliveryTimestamp(System.currentTimeMillis() + delay.toMillis());
            }
            ensureProducer().send(mb.build());
        } catch (RuntimeException e) {
            throw e;
        } catch (Exception e) {
            throw new IllegalStateException("rocketmq send " + tag + " failed: " + e.getMessage(), e);
        }
    }

    private Producer ensureProducer() {
        Producer p = this.producer;
        if (p != null) {
            return p;
        }
        synchronized (this) {
            if (this.producer != null) {
                return this.producer;
            }
            try {
                ClientConfiguration cfg = buildClientConfig(props.getMq());
                this.producer = provider.newProducerBuilder()
                        .setClientConfiguration(cfg)
                        .setTopics(MqMessages.TOPIC, MqMessages.RETRY_TOPIC)
                        .build();
                log.info("rocketmq producer connected endpoint={}", props.getMq().getEndpoint());
                return this.producer;
            } catch (Exception e) {
                throw new IllegalStateException("rocketmq producer init failed: " + e.getMessage(), e);
            }
        }
    }

    public static ClientConfiguration buildClientConfig(UpseekProperties.Mq mq) {
        ClientConfigurationBuilder b = ClientConfiguration.newBuilder()
                .setEndpoints(mq.getEndpoint())
                .enableSsl(false)
                .enableVirtualThreads(true)
                .setRequestTimeout(Duration.ofSeconds(10));
        if (mq.getAccessKey() != null && !mq.getAccessKey().isBlank()) {
            b.setCredentialProvider(new StaticSessionCredentialsProvider(
                    mq.getAccessKey(), mq.getSecretKey() == null ? "" : mq.getSecretKey()));
        }
        return b.build();
    }

    @PreDestroy
    public void close() {
        Producer p = this.producer;
        if (p != null) {
            try {
                p.close();
            } catch (Exception e) {
                log.debug("rocketmq producer close error: {}", e.getMessage());
            }
        }
    }
}
