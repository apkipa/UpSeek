package com.upseek.search;

import co.elastic.clients.elasticsearch.ElasticsearchClient;
import com.upseek.core.UpseekProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Elasticsearch 9.5 client for video metadata & subtitle inverted indexes.
 */
@Configuration
public class ElasticsearchConfig {

    @Bean(destroyMethod = "close")
    public ElasticsearchClient elasticsearchClient(UpseekProperties props) {
        UpseekProperties.Elasticsearch es = props.getElasticsearch();
        return ElasticsearchClient.of(b -> {
            b.host(es.getUrl());
            if (es.getUsername() != null && !es.getUsername().isBlank()) {
                b.usernameAndPassword(es.getUsername(), es.getPassword() == null ? "" : es.getPassword());
            }
            return b;
        });
    }
}
