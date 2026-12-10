package com.upseek.core;

import co.elastic.clients.elasticsearch.ElasticsearchClient;
import java.util.LinkedHashMap;
import java.util.Map;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.connection.RedisConnection;
import org.springframework.data.redis.connection.RedisConnectionFactory;
import org.springframework.stereotype.Service;

/**
 * Dependency readiness check for GET /readyz (MySQL + redis-core + Elasticsearch).
 */
@Service
public class ReadinessService {

    private final DataSource dataSource;
    private final RedisConnectionFactory coreRedisFactory;
    private final ElasticsearchClient esClient;

    public ReadinessService(
            DataSource dataSource,
            @Qualifier("coreRedisConnectionFactory") RedisConnectionFactory coreRedisFactory,
            ElasticsearchClient esClient) {
        this.dataSource = dataSource;
        this.coreRedisFactory = coreRedisFactory;
        this.esClient = esClient;
    }

    public ReadinessReport check() {
        boolean ready = true;
        Map<String, Object> details = new LinkedHashMap<>();

        try (var conn = dataSource.getConnection();
             var st = conn.createStatement()) {
            st.setQueryTimeout(2);
            st.execute("SELECT 1");
            details.put("mysql", "ok");
        } catch (Exception e) {
            ready = false;
            details.put("mysql", rootMessage(e));
        }

        try (RedisConnection conn = coreRedisFactory.getConnection()) {
            String pong = conn.ping();
            if ("PONG".equalsIgnoreCase(pong)) {
                details.put("redis_core", "ok");
            } else {
                ready = false;
                details.put("redis_core", "unexpected ping: " + pong);
            }
        } catch (Exception e) {
            ready = false;
            details.put("redis_core", rootMessage(e));
        }

        try {
            boolean ok = esClient.ping().value();
            if (ok) {
                details.put("elasticsearch", "ok");
            } else {
                ready = false;
                details.put("elasticsearch", "ping returned false");
            }
        } catch (Exception e) {
            ready = false;
            details.put("elasticsearch", rootMessage(e));
        }

        details.put("ready", ready);
        return new ReadinessReport(ready, details);
    }

    private static String rootMessage(Throwable t) {
        Throwable cur = t;
        while (cur.getCause() != null) {
            cur = cur.getCause();
        }
        return cur.getMessage() != null ? cur.getMessage() : cur.getClass().getSimpleName();
    }

    public record ReadinessReport(boolean ready, Map<String, Object> body) {}
}
