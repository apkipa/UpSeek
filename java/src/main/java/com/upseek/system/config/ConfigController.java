package com.upseek.system.config;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.annotation.JsonProperty;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.NullNode;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.dal.entity.SysConfigEntity;
import jakarta.servlet.http.HttpServletRequest;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.Optional;
import java.util.Set;
import org.springframework.http.ResponseEntity;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PatchMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Admin configuration API for scalar {@code sys_config} keys and AI providers.
 * Preserves the exact camelCase contract on {@code /api/v1/config/sys} required by frontend.
 */
@RestController
@RequestMapping("/api/v1/config")
@PreAuthorize("hasRole('ADMIN')")
public class ConfigController {

    private static final int MAX_CONFIG_BYTES = 64 * 1024;
    private static final String SESSDATA_KEY = "extractor.bilibili";

    public static final int DEFAULT_SUBTITLE_CANDIDATES = 300;
    public static final int DEFAULT_SUBTITLE_MAX_HITS = 2000;
    public static final int DEFAULT_VISUAL_K = 1000;
    public static final String KEY_VISUAL_PROMPTS = "search.visual.prompts";
    public static final String DEFAULT_VISUAL_TEXT_PROMPT =
            "Find the video frame that matches this description:";
    public static final String DEFAULT_VISUAL_IMAGE_PROMPT =
            "Describe the visual content of this video frame.";
    public static final String DEFAULT_VISUAL_IMAGE_TEXT_PROMPT =
            "Select the video frame that aligns with the given text and image:";

    private static final Map<String, String> AI_CONFIG_KEYS = Map.of(
            "visual", AiProviderService.KEY_VISUAL,
            "asr", AiProviderService.KEY_ASR,
            "llm", AiProviderService.KEY_LLM);

    enum FieldKind {
        INT("int"),
        FLOAT("float"),
        BOOL("bool"),
        STRING("string");

        final String wireName;

        FieldKind(String wireName) {
            this.wireName = wireName;
        }
    }

    record SysField(String name, FieldKind kind, Double min, Double max, double step, Object defaultValue) {
        SysFieldSpec spec() {
            return new SysFieldSpec(name, kind.wireName, min, max, step == 0 ? 1 : step);
        }

        Object parse(JsonNode raw) {
            if (raw == null || raw.isNull() || raw.isMissingNode()) {
                throw new IllegalArgumentException("must be a " + kind.wireName);
            }
            return switch (kind) {
                case INT -> {
                    if (!raw.isIntegralNumber() || !raw.canConvertToInt()) {
                        throw new IllegalArgumentException("must be an integer");
                    }
                    int n = raw.intValue();
                    if (min != null && n < min) {
                        throw new IllegalArgumentException("must be >= " + formatBound(min));
                    }
                    if (max != null && n > max) {
                        throw new IllegalArgumentException("must be <= " + formatBound(max));
                    }
                    yield n;
                }
                case FLOAT -> {
                    if (!raw.isNumber() || !Double.isFinite(raw.doubleValue())) {
                        throw new IllegalArgumentException("must be a number");
                    }
                    double d = raw.doubleValue();
                    if (min != null && d < min) {
                        throw new IllegalArgumentException("must be >= " + formatBound(min));
                    }
                    if (max != null && d > max) {
                        throw new IllegalArgumentException("must be <= " + formatBound(max));
                    }
                    yield d;
                }
                case BOOL -> {
                    if (!raw.isBoolean()) {
                        throw new IllegalArgumentException("must be a boolean");
                    }
                    yield raw.booleanValue();
                }
                case STRING -> {
                    if (!raw.isTextual()) {
                        throw new IllegalArgumentException("must be a string");
                    }
                    yield raw.asText().trim();
                }
            };
        }

        private static String formatBound(double v) {
            return v == Math.rint(v) ? String.valueOf((long) v) : String.valueOf(v);
        }
    }

    record SysKeySpec(String key, List<SysField> fields) {
        Map<String, Object> defaults() {
            Map<String, Object> out = new LinkedHashMap<>();
            for (SysField f : fields) {
                out.put(f.name(), f.defaultValue());
            }
            return out;
        }

        List<SysFieldSpec> fieldSpecs() {
            return fields.stream().map(SysField::spec).toList();
        }
    }

    public record SysFieldSpec(
            @JsonProperty("name") String name,
            @JsonProperty("type") String type,
            @JsonInclude(JsonInclude.Include.NON_NULL) @JsonProperty("min") Double min,
            @JsonInclude(JsonInclude.Include.NON_NULL) @JsonProperty("max") Double max,
            @JsonProperty("step") double step) {}

    public record SysConfigItem(
            @JsonProperty("key") String key,
            @JsonProperty("value") Map<String, Object> value,
            @JsonProperty("defaultValue") Map<String, Object> defaultValue,
            @JsonProperty("isOverridden") boolean isOverridden,
            @JsonInclude(JsonInclude.Include.ALWAYS) @JsonProperty("updatedAt") String updatedAt,
            @JsonProperty("fields") List<SysFieldSpec> fields) {}

    public record SysPatchError(
            @JsonProperty("key") String key,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) @JsonProperty("field") String field,
            @JsonProperty("message") String message) {}

    public record ListAiModelsRequest(String modelKey, String endpoint, String credential) {}

    private static final List<SysKeySpec> SYS_KEYS = List.of(
            new SysKeySpec("search.subtitle.candidates", List.of(
                    new SysField("c", FieldKind.INT, 50.0, 5000.0, 1, DEFAULT_SUBTITLE_CANDIDATES))),
            new SysKeySpec("search.subtitle.m", List.of(
                    new SysField("m", FieldKind.INT, 1.0, null, 1, DEFAULT_SUBTITLE_MAX_HITS))),
            new SysKeySpec("search.visual.k", List.of(
                    new SysField("k", FieldKind.INT, 1.0, null, 1, DEFAULT_VISUAL_K))),
            new SysKeySpec(KEY_VISUAL_PROMPTS, List.of(
                    new SysField("text", FieldKind.STRING, null, null, 1, DEFAULT_VISUAL_TEXT_PROMPT),
                    new SysField("image", FieldKind.STRING, null, null, 1, DEFAULT_VISUAL_IMAGE_PROMPT),
                    new SysField("image_text", FieldKind.STRING, null, null, 1, DEFAULT_VISUAL_IMAGE_TEXT_PROMPT))),
            new SysKeySpec("summary.auto", List.of(
                    new SysField("enabled", FieldKind.BOOL, null, null, 1, false))),
            new SysKeySpec("visual.frames", List.of(
                    new SysField("mad_threshold", FieldKind.FLOAT, 0.5, 15.0, 0.5, 3.0),
                    new SysField("max_gap_sec", FieldKind.INT, 2.0, 60.0, 1, 10),
                    new SysField("cluster_tau", FieldKind.FLOAT, 0.85, 0.995, 0.005, 0.96))),
            new SysKeySpec("sprite.master", List.of(
                    new SysField("min_interval_sec", FieldKind.INT, 1.0, 60.0, 1, 5),
                    new SysField("max_sheets", FieldKind.INT, 1.0, 36.0, 1, 18))),
            new SysKeySpec("summary.sprite", List.of(
                    new SysField("min_interval_sec", FieldKind.INT, 1.0, 300.0, 1, 5),
                    new SysField("cols", FieldKind.INT, 2.0, 6.0, 1, 4),
                    new SysField("rows", FieldKind.INT, 2.0, 6.0, 1, 4),
                    new SysField("max_sheets", FieldKind.INT, 0.0, 36.0, 1, 18))),
            new SysKeySpec("task.retention", List.of(
                    new SysField("done_days", FieldKind.INT, 1.0, null, 1, 30),
                    new SysField("failed_days", FieldKind.INT, 1.0, null, 1, 90))),
            new SysKeySpec("ratelimit.login", List.of(
                    new SysField("limit", FieldKind.INT, 0.0, null, 1, 20),
                    new SysField("window_sec", FieldKind.INT, 1.0, null, 1, 60))),
            new SysKeySpec("ratelimit.search", List.of(
                    new SysField("limit", FieldKind.INT, 0.0, null, 1, 60),
                    new SysField("window_sec", FieldKind.INT, 1.0, null, 1, 60))),
            new SysKeySpec("ratelimit.ingest", List.of(
                    new SysField("limit", FieldKind.INT, 0.0, null, 1, 10),
                    new SysField("window_sec", FieldKind.INT, 1.0, null, 1, 60))),
            new SysKeySpec("ratelimit.summary", List.of(
                    new SysField("limit", FieldKind.INT, 0.0, null, 1, 5),
                    new SysField("window_sec", FieldKind.INT, 1.0, null, 1, 60))),
            new SysKeySpec(SESSDATA_KEY, List.of(
                    new SysField("sessdata", FieldKind.STRING, null, null, 1, ""))));

    private static final Map<String, SysKeySpec> SYS_KEY_MAP;
    private static final List<String> SYS_KEY_IDS;

    static {
        Map<String, SysKeySpec> byKey = new LinkedHashMap<>();
        List<String> ids = new ArrayList<>();
        for (SysKeySpec spec : SYS_KEYS) {
            byKey.put(spec.key(), spec);
            ids.add(spec.key());
        }
        SYS_KEY_MAP = Map.copyOf(byKey);
        SYS_KEY_IDS = List.copyOf(ids);
    }

    private final SysConfigService sysConfig;
    private final AiProviderService aiProviders;
    private final ObjectMapper mapper;

    public ConfigController(SysConfigService sysConfig, AiProviderService aiProviders, ObjectMapper mapper) {
        this.sysConfig = sysConfig;
        this.aiProviders = aiProviders;
        this.mapper = mapper;
    }

    @GetMapping("/sys")
    public Map<String, Object> listSysConfig() {
        Map<String, SysConfigEntity> rows = sysConfig.rows(SYS_KEY_IDS);
        return Map.of("items", buildSysItems(rows));
    }

    @PatchMapping("/sys")
    public ResponseEntity<Map<String, Object>> patchSysConfig(HttpServletRequest request) {
        String body = readBoundedBody(request);
        JsonNode root;
        try {
            root = mapper.readTree(body);
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (root == null || !root.isObject()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }

        Map<String, String> upserts = new LinkedHashMap<>();
        List<SysPatchError> errs = new ArrayList<>();
        JsonNode upsertsNode = root.get("upserts");
        if (upsertsNode != null && !upsertsNode.isNull()) {
            if (!upsertsNode.isObject()) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            for (SysKeySpec spec : SYS_KEYS) {
                JsonNode rawVal = upsertsNode.get(spec.key());
                if (rawVal == null) {
                    continue;
                }
                List<SysPatchError> fieldErrs = new ArrayList<>();
                String canonical = validateSysValue(spec, rawVal, fieldErrs);
                if (!fieldErrs.isEmpty()) {
                    errs.addAll(fieldErrs);
                } else {
                    upserts.put(spec.key(), canonical);
                }
            }
            Iterator<String> fieldNames = upsertsNode.fieldNames();
            while (fieldNames.hasNext()) {
                String k = fieldNames.next();
                if (!SYS_KEY_MAP.containsKey(k)) {
                    errs.add(new SysPatchError(k, null, "is not a managed config key"));
                }
            }
        }

        List<String> resets = new ArrayList<>();
        JsonNode resetsNode = root.get("resets");
        if (resetsNode != null && !resetsNode.isNull()) {
            if (!resetsNode.isArray()) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            Set<String> seen = new LinkedHashSet<>();
            for (JsonNode item : resetsNode) {
                if (!item.isTextual()) {
                    throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
                }
                String k = item.asText();
                if (!SYS_KEY_MAP.containsKey(k)) {
                    errs.add(new SysPatchError(k, null, "is not a managed config key"));
                    continue;
                }
                if (seen.add(k)) {
                    resets.add(k);
                }
            }
        }

        for (String key : resets) {
            if (upserts.containsKey(key)) {
                errs.add(new SysPatchError(key, null, "cannot be written and reset in the same request"));
            }
        }

        if (!errs.isEmpty()) {
            return ResponseEntity.badRequest().body(Map.of("error", "invalid_config", "errors", errs));
        }
        if (upserts.isEmpty() && resets.isEmpty()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }

        if (upserts.containsKey(SESSDATA_KEY) && isMaskedSessdata(upserts.get(SESSDATA_KEY))) {
            Map<String, SysConfigEntity> rows = sysConfig.rows(List.of(SESSDATA_KEY));
            SysConfigEntity stored = rows.get(SESSDATA_KEY);
            String realSessdata = extractStoredSessdata(stored);
            if (realSessdata == null || realSessdata.isEmpty() || "***".equals(realSessdata)) {
                throw new ApiException(409, "stale_config");
            }
            try {
                upserts.put(SESSDATA_KEY, mapper.writeValueAsString(Map.of("sessdata", realSessdata)));
            } catch (Exception e) {
                throw new ApiException(400, "invalid_config");
            }
        }

        sysConfig.patch(upserts, resets);
        Map<String, SysConfigEntity> rows = sysConfig.rows(SYS_KEY_IDS);
        return ResponseEntity.ok(Map.of("items", buildSysItems(rows)));
    }

    @GetMapping("/ai")
    public Map<String, Object> getAiConfig() {
        Map<String, Object> configs = new LinkedHashMap<>();
        for (String shortName : List.of("visual", "asr", "llm")) {
            String key = AI_CONFIG_KEYS.get(shortName);
            Optional<String> raw = sysConfig.getRaw(key);
            if (raw.isEmpty()) {
                configs.put(shortName, NullNode.getInstance());
                continue;
            }
            try {
                String masked = aiProviders.mask(raw.get());
                configs.put(shortName, mapper.readTree(masked));
            } catch (Exception e) {
                throw new ApiException(500, "config_error");
            }
        }
        return Map.of("configs", configs);
    }

    @PutMapping("/ai/{name}")
    public Map<String, Object> putAiConfig(@PathVariable String name, HttpServletRequest request) {
        PreparedAiConfig prepared = prepareAiConfig(name, request);
        sysConfig.set(prepared.key(), prepared.mergedJson());
        JsonNode maskedNode = maskToNode(prepared.mergedJson());
        return Map.of("key", prepared.key(), "config", maskedNode);
    }

    @PostMapping("/ai/{name}/test")
    public Map<String, Object> testAiConfig(@PathVariable String name, HttpServletRequest request) {
        PreparedAiConfig prepared = prepareAiConfig(name, request);
        JsonNode maskedNode = maskToNode(prepared.mergedJson());
        return Map.of("ok", true, "key", prepared.key(), "config", maskedNode);
    }

    @PostMapping("/ai/{name}/models")
    public Map<String, Object> listAiModels(
            @PathVariable String name, @RequestBody ListAiModelsRequest req) {
        String key = AI_CONFIG_KEYS.get(name);
        if (key == null) {
            throw new ApiException(400, "unknown_config");
        }
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        String existing = sysConfig.getRaw(key).orElse(null);
        try {
            List<String> models = aiProviders.listRemoteModels(
                    req.endpoint(), req.credential(), req.modelKey(), existing);
            return Map.of("models", models);
        } catch (IllegalArgumentException e) {
            throw new ApiException(422, "invalid_config", Map.of("detail", e.getMessage()));
        }
    }

    private record PreparedAiConfig(String key, String mergedJson) {}

    private PreparedAiConfig prepareAiConfig(String name, HttpServletRequest request) {
        String key = AI_CONFIG_KEYS.get(name);
        if (key == null) {
            throw new ApiException(400, "unknown_config");
        }
        String body = readBoundedBody(request);
        String existing = sysConfig.getRaw(key).orElse(null);
        String merged;
        try {
            merged = aiProviders.mergeMasked(body, existing);
        } catch (IllegalArgumentException e) {
            throw new ApiException(400, "invalid_config");
        }
        try {
            aiProviders.validateAndProbe(key, merged);
        } catch (IllegalArgumentException e) {
            throw new ApiException(422, "invalid_config", Map.of("detail", e.getMessage()));
        }
        return new PreparedAiConfig(key, merged);
    }

    private JsonNode maskToNode(String rawJson) {
        try {
            return mapper.readTree(aiProviders.mask(rawJson));
        } catch (Exception e) {
            throw new ApiException(500, "config_error");
        }
    }

    private String readBoundedBody(HttpServletRequest request) {
        try (InputStream in = request.getInputStream()) {
            byte[] buf = in.readNBytes(MAX_CONFIG_BYTES + 1);
            if (buf.length > MAX_CONFIG_BYTES) {
                throw new ApiException(413, "config_too_large");
            }
            if (buf.length == 0) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            return new String(buf, StandardCharsets.UTF_8);
        } catch (IOException e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
    }

    private List<SysConfigItem> buildSysItems(Map<String, SysConfigEntity> rows) {
        List<SysConfigItem> out = new ArrayList<>(SYS_KEYS.size());
        for (SysKeySpec spec : SYS_KEYS) {
            Map<String, Object> defaults = spec.defaults();
            Map<String, Object> value = spec.defaults();
            SysConfigEntity row = rows.get(spec.key());
            boolean stored = row != null;
            String updatedAt = null;
            if (stored) {
                if (row.getUpdatedAt() != null) {
                    updatedAt = row.getUpdatedAt().toString();
                }
                try {
                    JsonNode obj = mapper.readTree(row.getCfgValue());
                    if (obj != null && obj.isObject()) {
                        for (SysField f : spec.fields()) {
                            JsonNode raw = obj.get(f.name());
                            if (raw == null) {
                                continue;
                            }
                            try {
                                value.put(f.name(), f.parse(raw));
                            } catch (IllegalArgumentException ignored) {
                                // invalid stored field falls back to default
                            }
                        }
                    }
                } catch (Exception ignored) {
                    // fall back to defaults
                }
            }
            boolean overridden = stored && !valuesEqual(value, defaults);
            if (SESSDATA_KEY.equals(spec.key())) {
                Object v = value.get("sessdata");
                if (v instanceof String s && !s.isEmpty()) {
                    value.put("sessdata", "***");
                }
            }
            out.add(new SysConfigItem(spec.key(), value, defaults, overridden, updatedAt, spec.fieldSpecs()));
        }
        return out;
    }

    private static boolean valuesEqual(Map<String, Object> a, Map<String, Object> b) {
        if (a.size() != b.size()) {
            return false;
        }
        for (Map.Entry<String, Object> e : a.entrySet()) {
            Object av = e.getValue();
            Object bv = b.get(e.getKey());
            if (av instanceof Number an && bv instanceof Number bn) {
                if (Double.compare(an.doubleValue(), bn.doubleValue()) != 0) {
                    return false;
                }
            } else if (!Objects.equals(av, bv)) {
                return false;
            }
        }
        return true;
    }

    private String validateSysValue(SysKeySpec spec, JsonNode raw, List<SysPatchError> errs) {
        if (raw == null || !raw.isObject()) {
            errs.add(new SysPatchError(spec.key(), null, "must be a JSON object"));
            return null;
        }
        Set<String> known = new LinkedHashSet<>();
        for (SysField f : spec.fields()) {
            known.add(f.name());
        }
        Iterator<String> names = raw.fieldNames();
        while (names.hasNext()) {
            String fieldName = names.next();
            if (!known.contains(fieldName)) {
                errs.add(new SysPatchError(spec.key(), fieldName, "is not a field of this key"));
            }
        }
        Map<String, Object> canonical = new LinkedHashMap<>();
        for (SysField f : spec.fields()) {
            JsonNode fieldNode = raw.get(f.name());
            if (fieldNode == null) {
                errs.add(new SysPatchError(spec.key(), f.name(), "is required"));
                continue;
            }
            try {
                canonical.put(f.name(), f.parse(fieldNode));
            } catch (IllegalArgumentException e) {
                errs.add(new SysPatchError(spec.key(), f.name(), e.getMessage()));
            }
        }
        if (!errs.isEmpty()) {
            return null;
        }
        try {
            return mapper.writeValueAsString(canonical);
        } catch (Exception e) {
            errs.add(new SysPatchError(spec.key(), null, "cannot encode value"));
            return null;
        }
    }

    private boolean isMaskedSessdata(String rawJson) {
        try {
            JsonNode n = mapper.readTree(rawJson);
            return n != null && n.path("sessdata").isTextual() && "***".equals(n.path("sessdata").asText());
        } catch (Exception e) {
            return false;
        }
    }

    private String extractStoredSessdata(SysConfigEntity row) {
        if (row == null || row.getCfgValue() == null) {
            return null;
        }
        try {
            JsonNode n = mapper.readTree(row.getCfgValue());
            return n != null && n.path("sessdata").isTextual() ? n.path("sessdata").asText() : null;
        } catch (Exception e) {
            return null;
        }
    }
}
