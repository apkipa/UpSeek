package com.upseek.system.config;

import com.baomidou.mybatisplus.core.conditions.query.LambdaQueryWrapper;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.github.benmanes.caffeine.cache.Cache;
import com.github.benmanes.caffeine.cache.Caffeine;
import com.upseek.dal.entity.SysConfigEntity;
import com.upseek.dal.mapper.SysConfigMapper;
import io.micrometer.core.instrument.MeterRegistry;
import jakarta.annotation.PostConstruct;
import jakarta.annotation.PreDestroy;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.Collection;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicBoolean;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.connection.Message;
import org.springframework.data.redis.connection.MessageListener;
import org.springframework.data.redis.connection.SubscriptionListener;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.listener.ChannelTopic;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Multi-level {@code sys_config} store:
 * Caffeine L1 (30s) -> redis-cache L2 ({@code upseek:cfg:{key}}, 30s) -> MySQL,
 * with redis-core Pub/Sub ({@code upseek:cfg:invalidate}) for instant cross-node L1 eviction.
 */
@Service
public class SysConfigService {

    public static final String INVALIDATE_CHANNEL = "upseek:cfg:invalidate";
    private static final String REDIS_PREFIX = "upseek:cfg:";
    private static final String ABSENT_SENTINEL = "\0__UPSEEK_ABSENT__";
    /** Standard JSON null sentinel shared in redis-cache L2 with Go to prevent penetration. */
    private static final String REDIS_NULL_SENTINEL = "null";
    private static final Duration CACHE_TTL = Duration.ofSeconds(30);
    private static final Logger log = LoggerFactory.getLogger(SysConfigService.class);

    private final SysConfigMapper mapper;
    private final StringRedisTemplate cacheRedis;
    private final StringRedisTemplate coreRedis;
    private final ObjectProvider<RedisMessageListenerContainer> pubSubContainerProvider;
    private final ObjectProvider<MeterRegistry> meterRegistryProvider;
    private final ObjectMapper json;
    private final TransactionTemplate txTemplate;
    private final Cache<String, String> l1Cache;
    private final AtomicBoolean subscribedOnce = new AtomicBoolean(false);
    private final InvalidationListener invalidationListener;

    public SysConfigService(
            SysConfigMapper mapper,
            @Qualifier("cacheRedisTemplate") StringRedisTemplate cacheRedis,
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            @Qualifier("coreRedisPubSubContainer") ObjectProvider<RedisMessageListenerContainer> pubSubContainerProvider,
            ObjectProvider<MeterRegistry> meterRegistryProvider,
            ObjectMapper json,
            TransactionTemplate txTemplate) {
        this.mapper = mapper;
        this.cacheRedis = cacheRedis;
        this.coreRedis = coreRedis;
        this.pubSubContainerProvider = pubSubContainerProvider;
        this.meterRegistryProvider = meterRegistryProvider;
        this.json = json;
        this.txTemplate = txTemplate;
        this.l1Cache = Caffeine.newBuilder()
                .expireAfterWrite(CACHE_TTL)
                .maximumSize(512)
                .build();
        this.invalidationListener = new InvalidationListener();
    }

    @PostConstruct
    void subscribeInvalidations() {
        RedisMessageListenerContainer container =
                pubSubContainerProvider != null ? pubSubContainerProvider.getIfAvailable() : null;
        if (container != null) {
            container.addMessageListener(invalidationListener, new ChannelTopic(INVALIDATE_CHANNEL));
        }
    }

    @PreDestroy
    void unsubscribeInvalidations() {
        RedisMessageListenerContainer container =
                pubSubContainerProvider != null ? pubSubContainerProvider.getIfAvailable() : null;
        if (container != null) {
            container.removeMessageListener(invalidationListener);
        }
    }

    private void onInvalidateMessage(Message message, byte[] pattern) {
        if (message == null || message.getBody() == null) {
            return;
        }
        String key = new String(message.getBody(), StandardCharsets.UTF_8).trim();
        if (key.isEmpty() || "*".equals(key)) {
            l1Cache.invalidateAll();
        } else {
            l1Cache.invalidate(key);
        }
    }

    /**
     * Invoked by Spring Data Redis {@link SubscriptionListener} whenever Redis
     * confirms {@code SUBSCRIBE} on {@value #INVALIDATE_CHANNEL}. The first
     * callback records the initial subscription; every subsequent confirmation
     * means a reconnect occurred and clears local L1 to self-heal missed
     * invalidations.
     */
    public void onChannelSubscribed() {
        if (!subscribedOnce.compareAndSet(false, true)) {
            MeterRegistry meters = meterRegistryProvider != null ? meterRegistryProvider.getIfAvailable() : null;
            if (meters != null) {
                meters.counter("upseek.pubsub.reconnects", "channel", INVALIDATE_CHANNEL).increment();
            }
            log.info("sys_config pubsub reconnected, clearing local L1 cache channel={}", INVALIDATE_CHANNEL);
            l1Cache.invalidateAll();
        }
    }

    private final class InvalidationListener implements MessageListener, SubscriptionListener {
        @Override
        public void onMessage(Message message, byte[] pattern) {
            onInvalidateMessage(message, pattern);
        }

        @Override
        public void onChannelSubscribed(byte[] channel, long count) {
            SysConfigService.this.onChannelSubscribed();
        }
    }

    public Optional<String> getRaw(String key) {
        if (key == null || key.isBlank()) {
            return Optional.empty();
        }
        // Caffeine Cache.get(key, loader) provides per-key singleflight locking against cache breakdown.
        String val = l1Cache.get(key, this::loadFromL2OrDb);
        if (val == null || ABSENT_SENTINEL.equals(val)) {
            return Optional.empty();
        }
        return Optional.of(val);
    }

    private String loadFromL2OrDb(String key) {
        if (cacheRedis != null) {
            try {
                String redisVal = cacheRedis.opsForValue().get(REDIS_PREFIX + key);
                if (redisVal != null) {
                    return REDIS_NULL_SENTINEL.equals(redisVal.trim()) ? ABSENT_SENTINEL : redisVal;
                }
            } catch (Exception e) {
                log.debug("sys_config L2 read failed key={} err={}", key, e.getMessage());
            }
        }
        SysConfigEntity row = mapper.selectById(key);
        if (row == null || row.getCfgValue() == null) {
            writeL2(key, REDIS_NULL_SENTINEL);
            return ABSENT_SENTINEL;
        }
        String val = row.getCfgValue();
        writeL2(key, val);
        return val;
    }

    public Optional<JsonNode> getJson(String key) {
        return getRaw(key).flatMap(raw -> {
            try {
                return Optional.of(json.readTree(raw));
            } catch (Exception e) {
                return Optional.empty();
            }
        });
    }

    public void set(String key, String rawJson) {
        mapper.upsert(key, rawJson);
        dropCaches(key);
        publishInvalidate(key);
    }

    /**
     * Atomically seeds a config key only if absent ({@code INSERT IGNORE}) so concurrent
     * multi-instance startups can never overwrite an already-configured value.
     */
    public boolean setIfAbsent(String key, String rawJson) {
        int inserted = mapper.insertIgnore(key, rawJson);
        if (inserted > 0) {
            dropCaches(key);
            publishInvalidate(key);
            return true;
        }
        l1Cache.invalidate(key);
        return false;
    }

    /**
     * Reads raw rows directly from MySQL, bypassing caches so management APIs observe
     * true row presence and {@code updated_at}.
     */
    public Map<String, SysConfigEntity> rows(Collection<String> keys) {
        if (keys == null || keys.isEmpty()) {
            return Collections.emptyMap();
        }
        List<SysConfigEntity> found = mapper.selectList(
                new LambdaQueryWrapper<SysConfigEntity>().in(SysConfigEntity::getCfgKey, keys));
        Map<String, SysConfigEntity> out = new LinkedHashMap<>();
        for (SysConfigEntity row : found) {
            out.put(row.getCfgKey(), row);
        }
        return out;
    }

    /**
     * Atomically applies batched upserts and resets in one MySQL transaction,
     * updating caches and broadcasting invalidation only after commit.
     */
    public void patch(Map<String, String> upserts, List<String> resets) {
        if ((upserts == null || upserts.isEmpty()) && (resets == null || resets.isEmpty())) {
            return;
        }
        txTemplate.executeWithoutResult(status -> {
            if (upserts != null) {
                for (Map.Entry<String, String> entry : upserts.entrySet()) {
                    mapper.upsert(entry.getKey(), entry.getValue());
                }
            }
            if (resets != null && !resets.isEmpty()) {
                mapper.delete(new LambdaQueryWrapper<SysConfigEntity>().in(SysConfigEntity::getCfgKey, resets));
            }
        });

        if (upserts != null) {
            for (String key : upserts.keySet()) {
                dropCaches(key);
                publishInvalidate(key);
            }
        }
        if (resets != null) {
            for (String key : resets) {
                dropCaches(key);
                publishInvalidate(key);
            }
        }
    }

    public int getInt(String key, String field, int defaultVal) {
        return getJson(key)
                .map(node -> node.get(field))
                .filter(v -> v != null && v.isNumber())
                .map(JsonNode::asInt)
                .orElse(defaultVal);
    }

    public double getDouble(String key, String field, double defaultVal) {
        return getJson(key)
                .map(node -> node.get(field))
                .filter(v -> v != null && v.isNumber())
                .map(JsonNode::asDouble)
                .orElse(defaultVal);
    }

    public boolean getBool(String key, String field, boolean defaultVal) {
        return getJson(key)
                .map(node -> node.get(field))
                .filter(v -> v != null && v.isBoolean())
                .map(JsonNode::asBoolean)
                .orElse(defaultVal);
    }

    public String getString(String key, String field, String defaultVal) {
        return getJson(key)
                .map(node -> node.get(field))
                .filter(v -> v != null && v.isTextual())
                .map(JsonNode::asText)
                .orElse(defaultVal);
    }

    private void writeL2(String key, String rawVal) {
        if (cacheRedis != null) {
            try {
                cacheRedis.opsForValue().set(REDIS_PREFIX + key, rawVal, CACHE_TTL);
            } catch (Exception e) {
                log.debug("sys_config L2 write failed key={} err={}", key, e.getMessage());
            }
        }
    }

    /**
     * Cache-Aside invalidation order matching Go {@code SysConfig.drop}:
     * delete L2 first, then evict L1 so a concurrent local reader cannot miss L1
     * and repopulate stale data from a not-yet-deleted L2 key.
     */
    private void dropCaches(String key) {
        if (cacheRedis != null) {
            try {
                cacheRedis.delete(REDIS_PREFIX + key);
            } catch (Exception e) {
                log.debug("sys_config L2 delete failed key={} err={}", key, e.getMessage());
            }
        }
        l1Cache.invalidate(key);
    }

    private void publishInvalidate(String key) {
        if (coreRedis != null) {
            try {
                coreRedis.convertAndSend(INVALIDATE_CHANNEL, key);
            } catch (Exception e) {
                log.debug("sys_config pubsub publish failed key={} err={}", key, e.getMessage());
            }
        }
    }
}
