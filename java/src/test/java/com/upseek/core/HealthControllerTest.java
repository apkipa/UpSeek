package com.upseek.core;

import static org.mockito.Mockito.when;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.header;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.upseek.system.auth.SecurityConfig;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.WebMvcTest;
import org.springframework.context.annotation.Import;
import org.springframework.test.context.bean.override.mockito.MockitoBean;
import org.springframework.test.web.servlet.MockMvc;

@WebMvcTest(controllers = HealthController.class)
@Import({SecurityConfig.class, JsonCodec.class, RequestIdFilter.class, GlobalExceptionHandler.class})
class HealthControllerTest {

    @Autowired
    private MockMvc mockMvc;

    @MockitoBean
    private ReadinessService readinessService;

    @Test
    void healthzIsPublicAndAttachesRequestId() throws Exception {
        mockMvc.perform(get("/healthz"))
                .andExpect(status().isOk())
                .andExpect(header().exists("X-Request-Id"))
                .andExpect(jsonPath("$.status").value("ok"));
    }

    @Test
    void readyzReturns200WhenAllDependenciesHealthy() throws Exception {
        when(readinessService.check())
                .thenReturn(new ReadinessService.ReadinessReport(
                        true, Map.of("mysql", "ok", "redis_core", "ok", "elasticsearch", "ok", "ready", true)));

        mockMvc.perform(get("/readyz"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.ready").value(true))
                .andExpect(jsonPath("$.mysql").value("ok"))
                .andExpect(jsonPath("$.elasticsearch").value("ok"));
    }

    @Test
    void readyzReturns503WhenAnyDependencyDown() throws Exception {
        when(readinessService.check())
                .thenReturn(new ReadinessService.ReadinessReport(
                        false, Map.of("mysql", "ok", "redis_core", "connection refused", "ready", false)));

        mockMvc.perform(get("/readyz"))
                .andExpect(status().isServiceUnavailable())
                .andExpect(jsonPath("$.ready").value(false));
    }

    @Test
    void protectedEndpointsRejectAnonymousWithGoCompatibleJson() throws Exception {
        mockMvc.perform(get("/api/v1/videos"))
                .andExpect(status().isUnauthorized())
                .andExpect(jsonPath("$.error").value("unauthorized"));
    }
}
