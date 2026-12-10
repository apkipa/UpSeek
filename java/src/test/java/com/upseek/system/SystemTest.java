package com.upseek.system;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyList;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;
import com.upseek.core.ApiException;
import com.upseek.core.JsonCodec;
import com.upseek.core.UpseekProperties;
import com.upseek.dal.entity.SysConfigEntity;
import com.upseek.dal.entity.SysUserEntity;
import com.upseek.dal.mapper.SysConfigMapper;
import com.upseek.dal.mapper.SysUserMapper;
import com.upseek.system.auth.AuthController;
import com.upseek.system.auth.RedisSessionStore;
import com.upseek.system.auth.SessionPrincipal;
import com.upseek.system.auth.UserController;
import com.upseek.system.auth.UserRole;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.ConfigController;
import com.upseek.system.config.SysConfigService;
import com.upseek.system.ratelimit.RateLimitService;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.core.script.RedisScript;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.http.HttpHeaders;
import org.springframework.http.ResponseEntity;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.security.authentication.UsernamePasswordAuthenticationToken;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.security.crypto.bcrypt.BCryptPasswordEncoder;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.transaction.support.TransactionCallback;
import org.springframework.transaction.support.TransactionTemplate;

class SystemTest {

    private final ObjectMapper mapper = new JsonCodec().objectMapper();

    @AfterEach
    void clearSecurity() {
        SecurityContextHolder.clearContext();
    }

    @Test
    void openAiBaseUrlMatchesGoRules() {
        assertThat(AiProviderService.openAiBaseUrl("http://127.0.0.1:8000")).isEqualTo("http://127.0.0.1:8000/v1");
        assertThat(AiProviderService.openAiBaseUrl("http://127.0.0.1:8000/")).isEqualTo("http://127.0.0.1:8000/v1");
        assertThat(AiProviderService.openAiBaseUrl("https://dashscope.aliyuncs.com/compatible-mode/v1/"))
                .isEqualTo("https://dashscope.aliyuncs.com/compatible-mode/v1");
    }

    @Test
    void aiProviderMaskMergeAndProbeWork() throws Exception {
        SysConfigService cfg = mock(SysConfigService.class);
        AiProviderService svc = new AiProviderService(cfg, mapper);

        String existing = """
                {"active_model":"m1","models":{
                  "m1":{"driver":"openai_compat","endpoint":"http://127.0.0.1:9999","credential":"sk-secret12345","model":"gpt-4o"},
                  "old":{"driver":"stub","endpoint":"http://127.0.0.1:1"}
                }}""";
        String masked = svc.mask(existing);
        JsonNode maskedNode = mapper.readTree(masked);
        assertThat(maskedNode.path("models").has("old")).isFalse();
        assertThat(maskedNode.path("models").path("m1").path("credential").asText()).isEqualTo("sk-***");

        String incoming = """
                {"active_model":"m1","models":{
                  "m1":{"driver":"openai_compat","endpoint":"http://127.0.0.1:9999","credential":"sk-***","model":"gpt-4o"}
                }}""";
        String merged = svc.mergeMasked(incoming, existing);
        assertThat(mapper.readTree(merged).path("models").path("m1").path("credential").asText())
                .isEqualTo("sk-secret12345");

        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        try {
            server.createContext("/readyz", ex -> {
                byte[] resp = "{\"model\":\"tencent/WeMM-Embedding-2B\",\"mrl_dims\":[512,1024,2048]}"
                        .getBytes(StandardCharsets.UTF_8);
                ex.sendResponseHeaders(200, resp.length);
                try (OutputStream os = ex.getResponseBody()) {
                    os.write(resp);
                }
            });
            server.createContext("/v1/models", ex -> {
                String auth = ex.getRequestHeaders().getFirst("Authorization");
                if (!"Bearer sk-secret12345".equals(auth)) {
                    ex.sendResponseHeaders(401, -1);
                    return;
                }
                byte[] resp = "{\"data\":[{\"id\":\"qwen/qwen-3\"},{\"id\":\"gpt-4o\"}]}"
                        .getBytes(StandardCharsets.UTF_8);
                ex.sendResponseHeaders(200, resp.length);
                try (OutputStream os = ex.getResponseBody()) {
                    os.write(resp);
                }
            });
            server.start();
            String base = "http://127.0.0.1:" + server.getAddress().getPort();

            String validVisual = """
                    {"active_model":"wemm","models":{"wemm":{"driver":"local_python","endpoint":"%s","model":"tencent/WeMM-Embedding-2B","dim":2048}}}"""
                    .formatted(base);
            svc.validateAndProbe(AiProviderService.KEY_VISUAL, validVisual);

            String badDimVisual = """
                    {"active_model":"wemm","models":{"wemm":{"driver":"local_python","endpoint":"%s","model":"tencent/WeMM-Embedding-2B","dim":256}}}"""
                    .formatted(base);
            assertThatThrownBy(() -> svc.validateAndProbe(AiProviderService.KEY_VISUAL, badDimVisual))
                    .isInstanceOf(IllegalArgumentException.class)
                    .hasMessageContaining("is not offered by the endpoint");

            List<String> models = svc.listRemoteModels(base, "sk-***", "m1", existing);
            assertThat(models).containsExactly("gpt-4o", "qwen/qwen-3");
        } finally {
            server.stop(0);
        }
    }

    @Test
    void sysConfigPreservesCamelCaseContractAndMasksSessdata() throws Exception {
        SysConfigService cfg = mock(SysConfigService.class);
        AiProviderService ai = new AiProviderService(cfg, mapper);
        ConfigController ctrl = new ConfigController(cfg, ai, mapper);

        SysConfigEntity bilibiliRow = new SysConfigEntity();
        bilibiliRow.setCfgKey("extractor.bilibili");
        bilibiliRow.setCfgValue("{\"sessdata\":\"real-cookie-value\"}");
        bilibiliRow.setUpdatedAt(Instant.parse("2026-12-10T01:02:03Z"));

        SysConfigEntity subRow = new SysConfigEntity();
        subRow.setCfgKey("search.subtitle.m");
        subRow.setCfgValue("{\"m\":3500}");
        subRow.setUpdatedAt(Instant.parse("2026-12-10T02:00:00Z"));

        when(cfg.rows(anyList())).thenReturn(Map.of(
                "extractor.bilibili", bilibiliRow,
                "search.subtitle.m", subRow));

        String jsonStr = mapper.writeValueAsString(ctrl.listSysConfig());
        JsonNode items = mapper.readTree(jsonStr).path("items");
        assertThat(items.size()).isEqualTo(14);

        JsonNode subItem = findByKey(items, "search.subtitle.m");
        assertThat(subItem.path("isOverridden").asBoolean()).isTrue();
        assertThat(subItem.path("value").path("m").asInt()).isEqualTo(3500);
        assertThat(subItem.path("defaultValue").path("m").asInt()).isEqualTo(2000);
        assertThat(subItem.path("updatedAt").asText()).isEqualTo("2026-12-10T02:00:00Z");

        JsonNode promptsItem = findByKey(items, "search.visual.prompts");
        assertThat(promptsItem.path("isOverridden").asBoolean()).isFalse();
        assertThat(promptsItem.has("updatedAt")).isTrue();
        assertThat(promptsItem.get("updatedAt").isNull()).isTrue();

        JsonNode biliItem = findByKey(items, "extractor.bilibili");
        assertThat(biliItem.path("value").path("sessdata").asText()).isEqualTo("***");
        assertThat(biliItem.path("isOverridden").asBoolean()).isTrue();

        // Patching with "***" restores the stored sessdata without leaking it
        MockHttpServletRequest patchReq = new MockHttpServletRequest();
        patchReq.setContent("{\"upserts\":{\"extractor.bilibili\":{\"sessdata\":\"***\"}}}"
                .getBytes(StandardCharsets.UTF_8));
        when(cfg.rows(eq(List.of("extractor.bilibili")))).thenReturn(Map.of("extractor.bilibili", bilibiliRow));
        ResponseEntity<Map<String, Object>> resp = ctrl.patchSysConfig(patchReq);
        assertThat(resp.getStatusCode().value()).isEqualTo(200);
        verify(cfg).patch(eq(Map.of("extractor.bilibili", "{\"sessdata\":\"real-cookie-value\"}")), eq(List.of()));

        // Invalid type (float for int) and 64-bit integer overflow return 400 with field errors
        MockHttpServletRequest badReq = new MockHttpServletRequest();
        badReq.setContent("{\"upserts\":{\"search.subtitle.m\":{\"m\":3.5}}}"
                .getBytes(StandardCharsets.UTF_8));
        ResponseEntity<Map<String, Object>> badResp = ctrl.patchSysConfig(badReq);
        assertThat(badResp.getStatusCode().value()).isEqualTo(400);
        assertThat(badResp.getBody()).containsEntry("error", "invalid_config");

        MockHttpServletRequest overflowReq = new MockHttpServletRequest();
        overflowReq.setContent("{\"upserts\":{\"search.subtitle.m\":{\"m\":99999999999999}}}"
                .getBytes(StandardCharsets.UTF_8));
        ResponseEntity<Map<String, Object>> overflowResp = ctrl.patchSysConfig(overflowReq);
        assertThat(overflowResp.getStatusCode().value()).isEqualTo(400);
        assertThat(overflowResp.getBody()).containsEntry("error", "invalid_config");

        // GET /api/v1/config/ai emits explicit null for unconfigured providers under global Include.NON_NULL
        when(cfg.getRaw(AiProviderService.KEY_VISUAL)).thenReturn(Optional.empty());
        when(cfg.getRaw(AiProviderService.KEY_ASR)).thenReturn(Optional.empty());
        when(cfg.getRaw(AiProviderService.KEY_LLM)).thenReturn(Optional.empty());
        JsonNode aiConfigs = mapper.readTree(mapper.writeValueAsString(ctrl.getAiConfig())).path("configs");
        assertThat(aiConfigs.has("visual")).isTrue();
        assertThat(aiConfigs.has("asr")).isTrue();
        assertThat(aiConfigs.has("llm")).isTrue();
        assertThat(aiConfigs.get("llm").isNull()).isTrue();
    }

    @Test
    void rateLimiterEnforcesAndSetsRetryAfterAndRespectsTrustedProxies() {
        StringRedisTemplate redis = mock(StringRedisTemplate.class);
        SysConfigService cfg = mock(SysConfigService.class);
        when(cfg.getInt("ratelimit.login", "limit", 20)).thenReturn(2);
        when(cfg.getInt("ratelimit.login", "window_sec", 60)).thenReturn(60);

        UpseekProperties props = new UpseekProperties();
        props.getHttp().setTrustedProxies(List.of("10.0.0.0/8"));
        RateLimitService limiter = new RateLimitService(redis, cfg, props);

        when(redis.execute(any(RedisScript.class), anyList(), eq("60"))).thenReturn(1L, 3L);

        MockHttpServletRequest req = new MockHttpServletRequest();
        req.setRemoteAddr("10.0.0.5");
        req.addHeader("X-Forwarded-For", "203.0.113.9, 10.0.0.1");
        MockHttpServletResponse resp = new MockHttpServletResponse();

        // Even if an authenticated principal is in SecurityContext, login rate limit MUST key by client IP
        SecurityContextHolder.getContext().setAuthentication(
                new UsernamePasswordAuthenticationToken(
                        new SessionPrincipal("sid", 99L, "alice", UserRole.MEMBER), null, List.of()));
        limiter.enforce("login", req, resp);
        assertThatThrownBy(() -> limiter.enforce("login", req, resp))
                .isInstanceOf(ApiException.class)
                .satisfies(ex -> {
                    ApiException api = (ApiException) ex;
                    assertThat(api.getHttpStatus()).isEqualTo(429);
                    assertThat(api.getErrorCode()).isEqualTo("rate_limited");
                });
        assertThat(resp.getHeader("Retry-After")).isEqualTo("60");
        verify(redis, org.mockito.Mockito.times(2))
                .execute(any(RedisScript.class), eq(List.of("upseek:ratelimit:login:203.0.113.9")), eq("60"));

        // Spoofed hostname in X-Forwarded-For must be ignored (no DNS lookup / rate-limit bypass)
        MockHttpServletRequest spoofReq = new MockHttpServletRequest();
        spoofReq.setRemoteAddr("10.0.0.5");
        spoofReq.addHeader("X-Forwarded-For", "198.51.100.7, evil.attacker.example, 10.0.0.1");
        when(redis.execute(any(RedisScript.class), anyList(), eq("60"))).thenReturn(1L);
        limiter.enforce("login", spoofReq, new MockHttpServletResponse());
        verify(redis).execute(any(RedisScript.class), eq(List.of("upseek:ratelimit:login:198.51.100.7")), eq("60"));
    }

    @Test
    @SuppressWarnings("unchecked")
    void sysConfigNegativeCachesAbsentKeysAndUserUpdateGuardsLastAdmin() {
        SysConfigMapper cfgMapper = mock(SysConfigMapper.class);
        ObjectProvider<RedisMessageListenerContainer> pubSub = mock(ObjectProvider.class);
        io.micrometer.core.instrument.simple.SimpleMeterRegistry meterReg =
                new io.micrometer.core.instrument.simple.SimpleMeterRegistry();
        ObjectProvider<io.micrometer.core.instrument.MeterRegistry> meterProvider = mock(ObjectProvider.class);
        when(meterProvider.getIfAvailable()).thenReturn(meterReg);
        SysConfigService cfgSvc =
                new SysConfigService(cfgMapper, null, null, pubSub, meterProvider, mapper, mock(TransactionTemplate.class));
        when(cfgMapper.selectById("ratelimit.search")).thenReturn(null);

        assertThat(cfgSvc.getRaw("ratelimit.search")).isEmpty();
        assertThat(cfgSvc.getRaw("ratelimit.search")).isEmpty();
        verify(cfgMapper, org.mockito.Mockito.times(1)).selectById("ratelimit.search");

        // Cache-Aside Delete: set() upserts DB and drops L1 so next read fetches authoritative DB value
        SysConfigEntity rateRow = new SysConfigEntity();
        rateRow.setCfgKey("ratelimit.search");
        rateRow.setCfgValue("{\"limit\":80,\"window_sec\":60}");
        when(cfgMapper.selectById("ratelimit.search")).thenReturn(rateRow);
        cfgSvc.set("ratelimit.search", "{\"limit\":80,\"window_sec\":60}");
        assertThat(cfgSvc.getInt("ratelimit.search", "limit", 60)).isEqualTo(80);

        // setIfAbsent uses INSERT IGNORE and evicts stale negative cache if another node won the race
        when(cfgMapper.selectById("ai.llm.config")).thenReturn(null);
        assertThat(cfgSvc.getRaw("ai.llm.config")).isEmpty();
        when(cfgMapper.insertIgnore("ai.llm.config", "{\"active_model\":\"\",\"models\":{}}")).thenReturn(0);
        assertThat(cfgSvc.setIfAbsent("ai.llm.config", "{\"active_model\":\"\",\"models\":{}}")).isFalse();
        SysConfigEntity concurrentRow = new SysConfigEntity();
        concurrentRow.setCfgKey("ai.llm.config");
        concurrentRow.setCfgValue("{\"active_model\":\"gpt-4o\",\"models\":{}}");
        when(cfgMapper.selectById("ai.llm.config")).thenReturn(concurrentRow);
        assertThat(cfgSvc.getRaw("ai.llm.config")).contains("{\"active_model\":\"gpt-4o\",\"models\":{}}");

        // Initial SUBSCRIBE confirmation must NOT evict L1 or increment reconnect counter
        SysConfigEntity updatedRow = new SysConfigEntity();
        updatedRow.setCfgKey("ai.llm.config");
        updatedRow.setCfgValue("{\"active_model\":\"claude\",\"models\":{}}");
        when(cfgMapper.selectById("ai.llm.config")).thenReturn(updatedRow);
        cfgSvc.onChannelSubscribed();
        assertThat(cfgSvc.getRaw("ai.llm.config")).contains("{\"active_model\":\"gpt-4o\",\"models\":{}}");
        assertThat(meterReg.find("upseek.pubsub.reconnects").counter()).isNull();

        // Subsequent SUBSCRIBE confirmation (after reconnect) evicts local L1 + increments counter
        cfgSvc.onChannelSubscribed();
        assertThat(cfgSvc.getRaw("ai.llm.config")).contains("{\"active_model\":\"claude\",\"models\":{}}");
        assertThat(meterReg.get("upseek.pubsub.reconnects")
                        .tag("channel", SysConfigService.INVALIDATE_CHANNEL)
                        .counter()
                        .count())
                .isEqualTo(1.0);

        // Shared redis-cache L2 JSON "null" negative caching + Cache-Aside Delete on set()
        StringRedisTemplate l2Redis = mock(StringRedisTemplate.class);
        org.springframework.data.redis.core.ValueOperations<String, String> l2Ops = mock(
                org.springframework.data.redis.core.ValueOperations.class);
        when(l2Redis.opsForValue()).thenReturn(l2Ops);
        SysConfigService cfgWithL2 =
                new SysConfigService(cfgMapper, l2Redis, null, pubSub, null, mapper, mock(TransactionTemplate.class));
        when(l2Ops.get("upseek:cfg:summary.auto")).thenReturn("null");
        assertThat(cfgWithL2.getRaw("summary.auto")).isEmpty();
        verify(cfgMapper, org.mockito.Mockito.never()).selectById("summary.auto");

        when(l2Ops.get("upseek:cfg:task.retention")).thenReturn(null);
        when(cfgMapper.selectById("task.retention")).thenReturn(null);
        assertThat(cfgWithL2.getRaw("task.retention")).isEmpty();
        verify(l2Ops).set(eq("upseek:cfg:task.retention"), eq("null"), any(Duration.class));

        cfgWithL2.set("task.retention", "{\"days\":14}");
        verify(l2Redis).delete("upseek:cfg:task.retention");

        SysUserMapper userMapper = mock(SysUserMapper.class);
        TransactionTemplate tx = mock(TransactionTemplate.class);
        when(tx.execute(any())).thenAnswer(inv -> ((TransactionCallback<?>) inv.getArgument(0)).doInTransaction(null));
        UserController users = new UserController(userMapper, new BCryptPasswordEncoder(), mock(RedisSessionStore.class), tx);

        SecurityContextHolder.getContext().setAuthentication(
                new UsernamePasswordAuthenticationToken(
                        new SessionPrincipal("sid", 1L, "admin1", UserRole.ADMIN), null, List.of()));
        SysUserEntity targetAdmin = new SysUserEntity();
        targetAdmin.setId(2L);
        targetAdmin.setUsername("admin2");
        targetAdmin.setRole("ADMIN");
        targetAdmin.setStatus("ACTIVE");
        when(userMapper.selectByIdForUpdate(2L)).thenReturn(targetAdmin);
        when(userMapper.countActiveAdmins()).thenReturn(1L);

        assertThatThrownBy(() -> users.update(2L, new UserController.UpdateUserRequest("DISABLED", null, null, false)))
                .isInstanceOf(ApiException.class)
                .satisfies(ex -> {
                    ApiException api = (ApiException) ex;
                    assertThat(api.getHttpStatus()).isEqualTo(409);
                    assertThat(api.getErrorCode()).isEqualTo("last_admin");
                });
        verify(userMapper, never()).updateById(any(SysUserEntity.class));
    }

    @Test
    void authLoginAndPasswordRevocationWork() {
        SysUserMapper userMapper = mock(SysUserMapper.class);
        PasswordEncoder encoder = new BCryptPasswordEncoder();
        RedisSessionStore sessions = mock(RedisSessionStore.class);
        RateLimitService rateLimit = mock(RateLimitService.class);
        UpseekProperties props = new UpseekProperties();
        AuthController auth = new AuthController(userMapper, encoder, sessions, rateLimit, props);

        SysUserEntity user = new SysUserEntity();
        user.setId(7L);
        user.setUsername("alice");
        user.setPasswordHash(encoder.encode("secret1234"));
        user.setRole("ADMIN");
        user.setStatus("ACTIVE");
        user.setCreatedAt(Instant.parse("2026-12-01T00:00:00Z"));

        when(userMapper.selectOne(any())).thenReturn(user);
        when(sessions.create(7L, "alice", "ADMIN")).thenReturn("sid-abc");
        when(sessions.ttl()).thenReturn(Duration.ofHours(168));

        MockHttpServletRequest req = new MockHttpServletRequest();
        MockHttpServletResponse resp = new MockHttpServletResponse();
        Map<String, Object> body = auth.login(new AuthController.LoginRequest("alice", "secret1234"), req, resp);
        assertThat(body).containsEntry("session_id", "sid-abc");
        assertThat(resp.getHeader(HttpHeaders.SET_COOKIE))
                .contains("upseek_session=sid-abc")
                .contains("HttpOnly")
                .contains("SameSite=Lax");

        // Change password revokes other sessions first; if Redis fails, DB is NOT updated
        SessionPrincipal principal = new SessionPrincipal("sid-abc", 7L, "alice", UserRole.ADMIN);
        SecurityContextHolder.getContext().setAuthentication(
                new UsernamePasswordAuthenticationToken(principal, null, List.of()));
        when(userMapper.selectById(7L)).thenReturn(user);
        when(sessions.deleteUserExcept(7L, "sid-abc")).thenThrow(new RuntimeException("redis down"));

        assertThatThrownBy(() -> auth.changePassword(
                        new AuthController.ChangePasswordRequest("secret1234", "newsecret999")))
                .isInstanceOf(ApiException.class)
                .extracting("errorCode")
                .isEqualTo("session_revoke_failed");
        verify(userMapper, never()).update(any(), any());

        // >72 UTF-8 byte password (e.g. 25 Chinese chars = 75 bytes) must not crash BCrypt with 500
        String longUtf8Pass = "密".repeat(25);
        assertThatThrownBy(() -> auth.login(new AuthController.LoginRequest("alice", longUtf8Pass), req, resp))
                .isInstanceOf(ApiException.class)
                .satisfies(ex -> {
                    ApiException api = (ApiException) ex;
                    assertThat(api.getHttpStatus()).isEqualTo(401);
                    assertThat(api.getErrorCode()).isEqualTo("invalid_credentials");
                });
        assertThatThrownBy(() -> auth.changePassword(
                        new AuthController.ChangePasswordRequest("secret1234", longUtf8Pass)))
                .isInstanceOf(ApiException.class)
                .satisfies(ex -> {
                    ApiException api = (ApiException) ex;
                    assertThat(api.getHttpStatus()).isEqualTo(400);
                    assertThat(api.getErrorCode()).isEqualTo("invalid_request");
                    assertThat(api.getExtra().get("detail")).asString().contains("72");
                });

        // /me rejects DISABLED user even if a stale session was not revoked yet
        user.setStatus("DISABLED");
        assertThatThrownBy(auth::me)
                .isInstanceOf(ApiException.class)
                .satisfies(ex -> assertThat(((ApiException) ex).getHttpStatus()).isEqualTo(401));
    }

    @Test
    void sessionAuthFilterFallsBackFromStaleCookieToCaseInsensitiveBearer() throws Exception {
        RedisSessionStore store = mock(RedisSessionStore.class);
        SessionPrincipal valid = new SessionPrincipal("good-sid", 3L, "bob", UserRole.MEMBER);
        when(store.get("stale-sid")).thenReturn(null);
        when(store.get("good-sid")).thenReturn(valid);

        com.upseek.system.auth.SessionAuthFilter filter = new com.upseek.system.auth.SessionAuthFilter(store);
        MockHttpServletRequest req = new MockHttpServletRequest();
        req.setCookies(new jakarta.servlet.http.Cookie(RedisSessionStore.SESSION_COOKIE, "stale-sid"));
        req.addHeader("Authorization", "bearer good-sid");
        MockHttpServletResponse resp = new MockHttpServletResponse();

        filter.doFilter(req, resp, new org.springframework.mock.web.MockFilterChain());
        SessionPrincipal resolved = SessionPrincipal.current();
        assertThat(resolved).isNotNull();
        assertThat(resolved.userId()).isEqualTo(3L);
        assertThat(resolved.role()).isEqualTo(UserRole.MEMBER);
    }

    private static JsonNode findByKey(JsonNode items, String key) {
        for (JsonNode n : items) {
            if (key.equals(n.path("key").asText())) {
                return n;
            }
        }
        throw new AssertionError("missing key " + key);
    }
}
