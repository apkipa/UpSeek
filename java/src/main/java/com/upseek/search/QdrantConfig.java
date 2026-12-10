package com.upseek.search;

import com.upseek.core.UpseekProperties;
import io.qdrant.client.QdrantClient;
import io.qdrant.client.QdrantGrpcClient;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Qdrant 1.20 gRPC client for visual frame cluster vector search & upsert.
 */
@Configuration
public class QdrantConfig {

    @Bean(destroyMethod = "close")
    public QdrantClient qdrantClient(UpseekProperties props) {
        UpseekProperties.Qdrant q = props.getQdrant();
        QdrantGrpcClient.Builder builder = QdrantGrpcClient.newBuilder(q.getGrpcHost(), q.getGrpcPort(), q.isUseTls());
        if (q.getApiKey() != null && !q.getApiKey().isBlank()) {
            builder.withApiKey(q.getApiKey());
        }
        return new QdrantClient(builder.build());
    }
}
