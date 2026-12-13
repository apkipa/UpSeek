package com.upseek.catalog.preview;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.UpseekProperties;
import com.upseek.system.config.SysConfigService;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.time.Instant;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import org.slf4j.MDC;
import org.springframework.stereotype.Service;

/**
 * Thin HTTP RPC client to the stateless Go Worker's internal Extractor service
 * ({@code 127.0.0.1:8103/internal/extract/*}), avoiding duplication of Bilibili
 * WBI/buvid and yt-dlp scraping logic in Java.
 */
@Service
public class ExtractorRpcClient {

    private static final Duration RPC_TIMEOUT = Duration.ofSeconds(45);

    public record PreviewItem(
            String sourceUrl,
            String sourceKey,
            String title,
            String partTitle,
            int durationSec,
            String coverUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerName,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerUid,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerSpaceUrl) {}

    public record PreviewRpcResult(String platform, List<PreviewItem> items) {}

    public record ExtractedMeta(
            String partId,
            String title,
            String partTitle,
            String description,
            int durationSec,
            Instant pubTime,
            String coverUrl,
            List<String> tags,
            String ownerUid,
            String ownerName,
            String ownerSpaceUrl,
            String ownerAvatarUrl) {}

    public record MetaRpcResult(
            String platform,
            String canonicalUrl,
            String sourceKey,
            Map<String, Object> fetchPayload,
            ExtractedMeta meta) {}

    public record ResolvedCreator(
            String platform, String uid, String name, String spaceUrl, String avatarUrl) {}

    private final String baseUrl;
    private final SysConfigService sysConfig;
    private final ObjectMapper mapper;
    private final HttpClient httpClient;

    public ExtractorRpcClient(UpseekProperties props, SysConfigService sysConfig, ObjectMapper mapper) {
        String url = props.getExtractor().getUrl();
        while (url.endsWith("/")) {
            url = url.substring(0, url.length() - 1);
        }
        this.baseUrl = url;
        this.sysConfig = sysConfig;
        this.mapper = mapper;
        this.httpClient = HttpClient.newBuilder()
                .connectTimeout(Duration.ofSeconds(5))
                .build();
    }

    public PreviewRpcResult preview(String rawUrl, int limit) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("url", rawUrl);
        body.put("limit", limit);
        body.put("bili_sessdata", biliSessdata());
        JsonNode resp = post("/internal/extract/preview", body);
        String platform = resp.path("platform").asText("");
        List<PreviewItem> items = mapper.convertValue(resp.path("items"), new TypeReference<>() {});
        return new PreviewRpcResult(platform, items == null ? List.of() : items);
    }

    public MetaRpcResult fetchMeta(String rawUrl) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("url", rawUrl);
        body.put("bili_sessdata", biliSessdata());
        JsonNode resp = post("/internal/extract/meta", body);
        String platform = resp.path("platform").asText("");
        String canonicalUrl = resp.path("canonical_url").asText(rawUrl);
        String sourceKey = resp.path("source_key").asText("");
        Map<String, Object> fetchPayload = mapper.convertValue(resp.path("fetch_payload"), new TypeReference<>() {});
        JsonNode m = resp.path("meta");
        Instant pubTime = null;
        if (m.has("pub_time") && m.get("pub_time").isTextual() && !m.get("pub_time").asText().isBlank()) {
            try {
                pubTime = Instant.parse(m.get("pub_time").asText());
            } catch (Exception ignored) {
                // leave null
            }
        }
        List<String> tags = m.has("tags") && m.get("tags").isArray()
                ? mapper.convertValue(m.get("tags"), new TypeReference<>() {})
                : List.of();
        ExtractedMeta meta = new ExtractedMeta(
                m.path("part_id").asText(""),
                m.path("title").asText(""),
                m.path("part_title").asText(""),
                m.path("description").asText(""),
                m.path("duration_sec").asInt(0),
                pubTime,
                m.path("cover_url").asText(""),
                tags,
                m.path("owner_uid").asText(""),
                m.path("owner_name").asText(""),
                m.path("owner_space_url").asText(""),
                m.path("owner_avatar_url").asText(""));
        return new MetaRpcResult(
                platform, canonicalUrl, sourceKey, fetchPayload == null ? Map.of() : fetchPayload, meta);
    }

    public ResolvedCreator resolveCreator(String rawUrl, String fallbackName) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("url", rawUrl);
        body.put("fallback_name", fallbackName == null ? "" : fallbackName);
        body.put("bili_sessdata", biliSessdata());
        JsonNode resp = post("/internal/extract/resolve-creator", body);
        return new ResolvedCreator(
                resp.path("platform").asText(""),
                resp.path("uid").asText(""),
                resp.path("name").asText(""),
                resp.path("space_url").asText(""),
                resp.path("avatar_url").asText(""));
    }

    private JsonNode post(String path, Map<String, Object> body) {
        try {
            String json = mapper.writeValueAsString(body);
            HttpRequest.Builder reqBuilder = HttpRequest.newBuilder(URI.create(baseUrl + path))
                    .timeout(RPC_TIMEOUT)
                    .header("Content-Type", "application/json")
                    .POST(HttpRequest.BodyPublishers.ofString(json, StandardCharsets.UTF_8));
            String reqId = MDC.get("request_id");
            if (reqId != null && !reqId.isBlank()) {
                reqBuilder.header("X-Request-Id", reqId);
            }
            HttpResponse<String> resp = httpClient.send(reqBuilder.build(), HttpResponse.BodyHandlers.ofString());
            JsonNode node = null;
            if (resp.body() != null && !resp.body().isBlank()) {
                try {
                    node = mapper.readTree(resp.body());
                } catch (Exception ignored) {
                    // non-json body
                }
            }
            if (resp.statusCode() == 200 && node != null) {
                return node;
            }
            String errCode = node != null ? node.path("error").asText("extractor_error") : "extractor_error";
            String detail = node != null ? node.path("detail").asText("") : "";
            if (resp.statusCode() == 400) {
                throw new ApiException(400, errCode);
            }
            String friendly = friendlyExtractorDetail(detail.isEmpty() ? "HTTP " + resp.statusCode() : detail);
            throw new ApiException(502, "extractor_error", Map.of("detail", friendly));
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(
                    502, "extractor_error", Map.of("detail", friendlyExtractorDetail(e.getMessage())), e);
        }
    }

    private String biliSessdata() {
        return sysConfig == null ? "" : sysConfig.getString("extractor.bilibili", "sessdata", "");
    }

    public static String friendlyExtractorDetail(String raw) {
        if (raw == null || raw.isBlank()) {
            return "上游平台请求失败";
        }
        String lower = raw.toLowerCase(Locale.ROOT);
        if (raw.contains("-352") || raw.contains("412")) {
            return "触发平台风控，请检查 SESSDATA 配置或稍后重试";
        }
        if (raw.contains("429") || lower.contains("too many requests")) {
            return "请求过于频繁（429），请稍后重试";
        }
        if (lower.contains("executable file not found")) {
            return "服务端未安装 yt-dlp";
        }
        if (raw.startsWith("yt-dlp:")) {
            return "yt-dlp 解析失败，请检查链接是否可公开访问";
        }
        if (raw.length() > 160) {
            return "上游平台请求失败";
        }
        return raw;
    }
}
