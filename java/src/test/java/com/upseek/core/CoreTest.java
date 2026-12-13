package com.upseek.core;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.system.auth.UserRole;
import java.nio.charset.StandardCharsets;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Set;
import org.junit.jupiter.api.Test;
import org.springframework.mock.web.MockHttpServletRequest;

class CoreTest {

    record SampleDto(long videoItemId, String sourceUrl, Instant createdAt, String optionalField) {}

    @Test
    void jsonCodecUsesSnakeCaseAndOmitsNulls() throws Exception {
        ObjectMapper mapper = JsonCodec.newObjectMapper();
        SampleDto dto = new SampleDto(42L, "https://example.com", Instant.parse("2026-12-10T00:00:00Z"), null);
        String json = mapper.writeValueAsString(dto);

        assertThat(json)
                .contains("\"video_item_id\":42")
                .contains("\"source_url\":\"https://example.com\"")
                .contains("\"created_at\":\"2026-12-10T00:00:00Z\"")
                .doesNotContain("optional_field");
    }

    @Test
    void apiExceptionAndEnumsMatchContracts() {
        ApiException ex = new ApiException(409, ErrorCodes.ALREADY_EXISTS, Map.of("existing_video_id", 7L));
        assertThat(ex.getHttpStatus()).isEqualTo(409);
        assertThat(ex.toBody()).containsEntry("error", "already_exists").containsEntry("existing_video_id", 7L);

        RuntimeException root = new IllegalStateException("s3 timeout");
        ApiException wrapped = new ApiException(502, ErrorCodes.STORAGE_ERROR, root);
        assertThat(wrapped.getCause()).isSameAs(root);
        MockHttpServletRequest req = new MockHttpServletRequest("POST", "/api/v1/uploads/init");
        var resp = new GlobalExceptionHandler().handleApi(wrapped, req);
        assertThat(resp.getStatusCode().value()).isEqualTo(502);
        assertThat(resp.getBody()).containsEntry("error", ErrorCodes.STORAGE_ERROR);
        assertThat(req.getAttribute(RequestIdFilter.ATTR_ERROR_CODE)).isEqualTo(ErrorCodes.STORAGE_ERROR);

        assertThat(UserRole.ADMIN.atLeast(UserRole.MEMBER)).isTrue();
        assertThat(UserRole.VIEWER.atLeast(UserRole.MEMBER)).isFalse();
        assertThat(TaskConstants.isTerminal(TaskConstants.STATUS_DONE)).isTrue();
        assertThat(TaskConstants.isSettleable(TaskConstants.STATUS_PENDING)).isTrue();
    }

    @Test
    void propertiesValidateS3Endpoints() {
        UpseekProperties ok = new UpseekProperties();
        ok.getS3().setPublicEndpoint("https://cdn.example.com/");
        ok.validate();
        assertThat(ok.getS3().getPublicEndpoint()).isEqualTo("https://cdn.example.com");

        UpseekProperties badPath = new UpseekProperties();
        badPath.getS3().setPublicEndpoint("https://cdn.example.com/prefix");
        assertThatThrownBy(badPath::validate).isInstanceOf(IllegalArgumentException.class);

        UpseekProperties badScheme = new UpseekProperties();
        badScheme.getS3().setEndpoint("ftp://127.0.0.1:8333");
        assertThatThrownBy(badScheme::validate).isInstanceOf(IllegalArgumentException.class);
    }

    @Test
    void urlRulesMatchGoOfflineParsingAndJumpRendering() {
        assertThat(UrlRules.isHttpUrl("https://www.bilibili.com/video/BV1xx411c7mD")).isTrue();
        assertThat(UrlRules.isHttpUrl("javascript:alert(1)")).isFalse();

        // BV <-> av bijection check (classic av2 / BV1xx411c7mD)
        long aid = UrlRules.bvToAv("BV1xx411c7mD");
        assertThat(aid).isEqualTo(2L);
        assertThat(UrlRules.avToBv(2L)).isEqualTo("BV1xx411c7mD");

        UrlRules.ParsedIds bili = UrlRules.analyze("https://www.bilibili.com/video/av2?p=3");
        assertThat(bili).isNotNull();
        assertThat(bili.externalId()).isEqualTo("BV1xx411c7mD");
        assertThat(bili.pageNo()).isEqualTo(3);
        assertThat(bili.canonicalUrl()).isEqualTo("https://www.bilibili.com/video/BV1xx411c7mD?p=3");
        assertThat(UrlRules.searchTokens("https://www.bilibili.com/video/av2?p=3"))
                .containsExactly("BV1xx411c7mD?p=3", "BV1xx411c7mD", "av2");
        assertThat(UrlRules.renderJumpUrl("bilibili", "https://www.bilibili.com/video/BV1xx411c7mD?p=2", 75))
                .isEqualTo("https://www.bilibili.com/video/BV1xx411c7mD?p=2&t=75");

        UrlRules.ParsedIds yt = UrlRules.analyze("https://youtu.be/dQw4w9WgXcQ?t=10");
        assertThat(yt).isNotNull();
        assertThat(yt.externalId()).isEqualTo("dQw4w9WgXcQ");
        assertThat(UrlRules.renderJumpUrl("youtube", "https://youtu.be/dQw4w9WgXcQ", 42))
                .isEqualTo("https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=42s");

        assertThat(UrlRules.normalizeTags(List.of(" Go ", "go", "", "Java"))).containsExactly("Go", "Java");

        // Malformed percent escape in query string must not throw IllegalArgumentException
        assertThat(UrlRules.analyze("https://www.bilibili.com/video/BV1xx411c7mD?p=2&title=100%25%ZZ")).isNull();
        assertThat(UrlRules.parseQueryParams("p=2&title=100%ZZ"))
                .containsEntry("p", "2")
                .containsEntry("title", "100%ZZ");
    }

    @Test
    void metricsConfigDeniesSseHttpDurationTimersOnly() {
        var filter = new MetricsConfig().denySseHttpDurationFilter();
        var reg = new io.micrometer.core.instrument.simple.SimpleMeterRegistry();
        reg.config().meterFilter(filter);

        reg.timer("http.server.requests", "uri", "/api/v1/tasks/events").record(java.time.Duration.ofMinutes(10));
        reg.timer("http.server.requests", "uri", "/api/v1/videos/{id}/events").record(java.time.Duration.ofMinutes(5));
        reg.timer("http.server.requests", "uri", "/api/v1/videos/{id}").record(java.time.Duration.ofMillis(12));

        assertThat(reg.find("http.server.requests").tag("uri", "/api/v1/tasks/events").timer()).isNull();
        assertThat(reg.find("http.server.requests").tag("uri", "/api/v1/videos/{id}/events").timer()).isNull();
        assertThat(reg.find("http.server.requests").tag("uri", "/api/v1/videos/{id}").timer()).isNotNull();
    }

    @Test
    void httpBodiesEnforcesSizeLimitsAndStrictKeys() {
        ObjectMapper mapper = JsonCodec.newObjectMapper();

        MockHttpServletRequest tooLarge = new MockHttpServletRequest();
        tooLarge.setContent("123456".getBytes(StandardCharsets.UTF_8));
        assertThatThrownBy(() -> HttpBodies.readNonEmptyUtf8(tooLarge, 4, 413, "config_too_large"))
                .isInstanceOf(ApiException.class)
                .satisfies(e -> {
                    ApiException ae = (ApiException) e;
                    assertThat(ae.getHttpStatus()).isEqualTo(413);
                    assertThat(ae.getErrorCode()).isEqualTo("config_too_large");
                });

        MockHttpServletRequest empty = new MockHttpServletRequest();
        empty.setContent("   ".getBytes(StandardCharsets.UTF_8));
        assertThat(HttpBodies.readStrictJsonObject(empty, 64, mapper, true, Set.of("parts"))).isNull();
        assertThatThrownBy(() -> HttpBodies.readStrictJsonObject(empty, 64, mapper, false, Set.of("parts")))
                .isInstanceOf(ApiException.class);

        MockHttpServletRequest extraKey = new MockHttpServletRequest();
        extraKey.setContent("{\"parts\":[1],\"evil\":true}".getBytes(StandardCharsets.UTF_8));
        assertThatThrownBy(() -> HttpBodies.readStrictJsonObject(extraKey, 64, mapper, true, Set.of("parts")))
                .isInstanceOf(ApiException.class);

        MockHttpServletRequest valid = new MockHttpServletRequest();
        valid.setContent("{\"parts\":[1,2]}".getBytes(StandardCharsets.UTF_8));
        JsonNode parsed = HttpBodies.readStrictJsonObject(valid, 64, mapper, true, Set.of("parts"));
        assertThat(parsed.path("parts")).hasSize(2);
    }
}
