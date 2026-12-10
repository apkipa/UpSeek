package com.upseek.core;

import java.net.URI;
import java.time.Duration;
import net.javacrumbs.shedlock.core.LockProvider;
import net.javacrumbs.shedlock.provider.redis.spring.RedisLockProvider;
import net.javacrumbs.shedlock.spring.annotation.EnableSchedulerLock;
import org.redisson.Redisson;
import org.redisson.api.RedissonClient;
import org.redisson.config.Config;
import org.redisson.config.SingleServerConfig;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Primary;
import org.springframework.data.redis.connection.RedisConnectionFactory;
import org.springframework.data.redis.connection.RedisStandaloneConfiguration;
import org.springframework.data.redis.connection.lettuce.LettuceClientConfiguration;
import org.springframework.data.redis.connection.lettuce.LettuceConnectionFactory;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.scheduling.annotation.EnableScheduling;

/**
 * Dual-pool Redis wiring matching DESIGN_v2 & docker-compose.yml:
 * - redis-core  (:6380, noeviction): sessions, rate limits, Redisson locks, Pub/Sub, ShedLock, task logs
 * - redis-cache (:6381, allkeys-lru): query embeddings, NormSeq cache, sys_config L2
 */
@Configuration
@EnableScheduling
@EnableSchedulerLock(defaultLockAtMostFor = "PT10M")
public class RedisConfig {

    @Bean("coreRedisConnectionFactory")
    @Primary
    public LettuceConnectionFactory coreRedisConnectionFactory(UpseekProperties props) {
        return createFactory(props.getRedis().getCoreAddr());
    }

    @Bean("cacheRedisConnectionFactory")
    public LettuceConnectionFactory cacheRedisConnectionFactory(UpseekProperties props) {
        return createFactory(props.getRedis().getCacheAddr());
    }

    @Bean("coreRedisTemplate")
    @Primary
    public StringRedisTemplate coreRedisTemplate(
            @Qualifier("coreRedisConnectionFactory") RedisConnectionFactory factory) {
        return new StringRedisTemplate(factory);
    }

    @Bean("cacheRedisTemplate")
    public StringRedisTemplate cacheRedisTemplate(
            @Qualifier("cacheRedisConnectionFactory") RedisConnectionFactory factory) {
        return new StringRedisTemplate(factory);
    }

    @Bean("coreRedisPubSubContainer")
    public RedisMessageListenerContainer coreRedisPubSubContainer(
            @Qualifier("coreRedisConnectionFactory") RedisConnectionFactory factory) {
        RedisMessageListenerContainer container = new RedisMessageListenerContainer();
        container.setConnectionFactory(factory);
        return container;
    }

    @Bean(destroyMethod = "shutdown")
    public RedissonClient redissonClient(UpseekProperties props) {
        ParsedRedis parsed = parseAddr(props.getRedis().getCoreAddr());
        Config config = new Config();
        SingleServerConfig single = config.useSingleServer()
                .setAddress((parsed.tls() ? "rediss://" : "redis://") + parsed.host() + ":" + parsed.port())
                .setDatabase(parsed.database())
                .setConnectTimeout(3000)
                .setTimeout(3000)
                .setConnectionMinimumIdleSize(2)
                .setConnectionPoolSize(16);
        if (parsed.username() != null && !parsed.username().isEmpty()) {
            single.setUsername(parsed.username());
        }
        if (parsed.password() != null && !parsed.password().isEmpty()) {
            single.setPassword(parsed.password());
        }
        return Redisson.create(config);
    }

    @Bean
    public LockProvider shedLockProvider(
            @Qualifier("coreRedisConnectionFactory") RedisConnectionFactory factory) {
        return new RedisLockProvider(factory, "upseek");
    }

    private static LettuceConnectionFactory createFactory(String rawAddr) {
        ParsedRedis parsed = parseAddr(rawAddr);
        RedisStandaloneConfiguration standalone = new RedisStandaloneConfiguration(parsed.host(), parsed.port());
        standalone.setDatabase(parsed.database());
        if (parsed.username() != null && !parsed.username().isEmpty()) {
            standalone.setUsername(parsed.username());
        }
        if (parsed.password() != null && !parsed.password().isEmpty()) {
            standalone.setPassword(parsed.password());
        }
        LettuceClientConfiguration.LettuceClientConfigurationBuilder clientBuilder =
                LettuceClientConfiguration.builder().commandTimeout(Duration.ofSeconds(3));
        if (parsed.tls()) {
            clientBuilder.useSsl();
        }
        return new LettuceConnectionFactory(standalone, clientBuilder.build());
    }

    static ParsedRedis parseAddr(String raw) {
        String s = raw == null ? "" : raw.trim();
        if (s.isEmpty()) {
            throw new IllegalArgumentException("redis address is required");
        }
        if (s.startsWith("redis://") || s.startsWith("rediss://")) {
            URI uri = URI.create(s);
            boolean tls = "rediss".equalsIgnoreCase(uri.getScheme());
            String host = uri.getHost();
            int port = uri.getPort() > 0 ? uri.getPort() : 6379;
            String username = null;
            String password = null;
            if (uri.getUserInfo() != null) {
                int idx = uri.getUserInfo().indexOf(':');
                if (idx >= 0) {
                    username = uri.getUserInfo().substring(0, idx);
                    password = uri.getUserInfo().substring(idx + 1);
                } else {
                    password = uri.getUserInfo();
                }
            }
            int db = 0;
            if (uri.getPath() != null && uri.getPath().length() > 1) {
                db = Integer.parseInt(uri.getPath().substring(1));
            }
            return new ParsedRedis(host, port, tls, username, password, db);
        }
        int colon = s.lastIndexOf(':');
        if (colon <= 0) {
            return new ParsedRedis(s, 6379, false, null, null, 0);
        }
        return new ParsedRedis(
                s.substring(0, colon),
                Integer.parseInt(s.substring(colon + 1)),
                false,
                null,
                null,
                0);
    }

    record ParsedRedis(String host, int port, boolean tls, String username, String password, int database) {}
}
