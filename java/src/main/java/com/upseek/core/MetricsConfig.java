package com.upseek.core;

import io.micrometer.core.instrument.config.MeterFilter;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Micrometer / Prometheus metric guardrails:
 * excludes long-lived SSE endpoints ({@code /api/v1/tasks/events},
 * {@code /api/v1/videos/{id}/events}) from {@code http.server.requests} duration
 * timers so multi-minute streams never skew HTTP latency histograms or P99/max.
 * Active SSE streams are tracked via {@code upseek_sse_active_connections}.
 */
@Configuration
public class MetricsConfig {

    @Bean
    public MeterFilter denySseHttpDurationFilter() {
        return MeterFilter.deny(id -> {
            if (!"http.server.requests".equals(id.getName())) {
                return false;
            }
            String uri = id.getTag("uri");
            return uri != null && uri.endsWith("/events");
        });
    }
}
