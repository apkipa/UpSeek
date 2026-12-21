package com.upseek.system.config;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.annotation.JsonProperty;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.InputStream;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.stereotype.Service;

/**
 * Manages {@code ai.visual.config}, {@code ai.asr.config}, and {@code ai.llm.config}:
 * default seeding, credential masking/merging, endpoint probing, model discovery,
 * and runtime provider resolution matching Go's {@code internal/providers}.
 */
@Service
public class AiProviderService {

    public static final String KEY_VISUAL = "ai.visual.config";
    public static final String KEY_ASR = "ai.asr.config";
    public static final String KEY_LLM = "ai.llm.config";

    public static final String DRIVER_LOCAL_PYTHON = "local_python";
    public static final String DRIVER_OPENAI_COMPAT = "openai_compat";
    public static final String DRIVER_BAILIAN = "bailian";

    public static final int DEFAULT_DIM = 2048;
    public static final int DEFAULT_BATCH_SIZE = 32;
    private static final int MAX_PROBE_BYTES = 2 * 1024 * 1024;
    private static final Duration PROBE_TIMEOUT = Duration.ofSeconds(3);
    private static final Set<Integer> VALID_DIMS = Set.of(64, 128, 256, 512, 1024, 2048);

    private static final Map<String, String> DEFAULTS = Map.of(
            KEY_VISUAL,
            "{\"active_model\":\"wemm_2b_2048d\",\"models\":{\"wemm_2b_2048d\":{\"driver\":\"local_python\","
                    + "\"endpoint\":\"http://127.0.0.1:8102\",\"model\":\"tencent/WeMM-Embedding-2B\","
                    + "\"dim\":2048,\"batch_size\":32}}}",
            KEY_ASR,
            "{\"active_model\":\"moss_transcribe\",\"models\":{\"moss_transcribe\":"
                    + "{\"driver\":\"local_python\",\"endpoint\":\"http://127.0.0.1:8101\"}}}",
            KEY_LLM,
            "{\"active_model\":\"\",\"models\":{}}");

    private static final Logger log = LoggerFactory.getLogger(AiProviderService.class);

    public record ModelEntry(
            @JsonProperty("driver") String driver,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) @JsonProperty("endpoint") String endpoint,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) @JsonProperty("credential") String credential,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) @JsonProperty("model") String model,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) @JsonProperty("dim") int dim,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) @JsonProperty("batch_size") int batchSize,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) @JsonProperty("vision") boolean vision) {

        public ModelEntry withCredential(String newCred) {
            return new ModelEntry(driver, endpoint, newCred, model, dim, batchSize, vision);
        }

        public int effectiveBatchSize() {
            if (DRIVER_BAILIAN.equals(driver)) {
                return (batchSize <= 0 || batchSize > 10) ? 10 : batchSize;
            }
            return batchSize > 0 ? batchSize : DEFAULT_BATCH_SIZE;
        }
    }

    public record ProviderConfig(
            @JsonProperty("active_model") String activeModel,
            @JsonProperty("models") Map<String, ModelEntry> models) {}

    public record ResolvedModel(
            String space,
            String driver,
            String endpoint,
            String credential,
            String model,
            int dim,
            int batchSize,
            boolean vision) {}

    private final SysConfigService sysConfig;
    private final ObjectMapper mapper;
    private final HttpClient httpClient;

    public AiProviderService(SysConfigService sysConfig, ObjectMapper mapper) {
        this.sysConfig = sysConfig;
        this.mapper = mapper;
        this.httpClient = HttpClient.newBuilder()
                .connectTimeout(PROBE_TIMEOUT)
                .build();
    }

    @EventListener(ApplicationReadyEvent.class)
    public void seedDefaultsOnStartup() {
        try {
            List<String> seeded = seedDefaults();
            if (!seeded.isEmpty()) {
                log.info("seeded default ai provider configs keys={}", seeded);
            }
        } catch (Exception e) {
            log.warn("failed to seed default ai provider configs: {}", e.getMessage());
        }
    }

    public List<String> seedDefaults() {
        List<String> seeded = new ArrayList<>();
        for (String key : List.of(KEY_VISUAL, KEY_ASR, KEY_LLM)) {
            Optional<String> existing = sysConfig.getRaw(key);
            if (existing.isPresent()) {
                Optional<String> cleaned = stripLegacyStub(key, existing.get());
                cleaned.ifPresent(val -> sysConfig.set(key, val));
                continue;
            }
            if (sysConfig.setIfAbsent(key, DEFAULTS.get(key))) {
                seeded.add(key);
            }
        }
        return seeded;
    }

    public static String openAiBaseUrl(String endpoint) {
        if (endpoint == null) {
            return "";
        }
        String base = endpoint.trim();
        while (base.endsWith("/")) {
            base = base.substring(0, base.length() - 1);
        }
        try {
            URI u = URI.create(base);
            if (u.getScheme() != null
                    && !u.getScheme().isEmpty()
                    && u.getHost() != null
                    && !u.getHost().isEmpty()
                    && (u.getRawPath() == null || u.getRawPath().isEmpty())) {
                return base + "/v1";
            }
        } catch (IllegalArgumentException ignored) {
            // keep as-is
        }
        return base;
    }

    public static String maskCredential(String secret) {
        if (secret == null || secret.isEmpty()) {
            return "";
        }
        if (secret.length() <= 6) {
            return "***";
        }
        return secret.substring(0, 3) + "***";
    }

    public String mask(String rawJson) {
        try {
            ProviderConfig cfg = mapper.readValue(rawJson, ProviderConfig.class);
            Map<String, ModelEntry> clean = new LinkedHashMap<>();
            String active = cfg.activeModel() != null ? cfg.activeModel() : "";
            if (cfg.models() != null) {
                for (Map.Entry<String, ModelEntry> e : cfg.models().entrySet()) {
                    ModelEntry m = e.getValue();
                    if (m == null || "stub".equals(m.driver())) {
                        if (e.getKey().equals(active)) {
                            active = "";
                        }
                        continue;
                    }
                    String cred = m.credential() != null && !m.credential().isEmpty()
                            ? maskCredential(m.credential())
                            : null;
                    clean.put(e.getKey(), m.withCredential(cred));
                }
            }
            return mapper.writeValueAsString(new ProviderConfig(active, clean));
        } catch (Exception e) {
            throw new IllegalArgumentException("invalid provider config json", e);
        }
    }

    public String mergeMasked(String incomingJson, String existingJson) {
        try {
            ProviderConfig in = mapper.readValue(incomingJson, ProviderConfig.class);
            Map<String, ModelEntry> models = new LinkedHashMap<>();
            if (in.models() != null) {
                models.putAll(in.models());
            }
            if (existingJson != null && !existingJson.isBlank()) {
                try {
                    ProviderConfig old = mapper.readValue(existingJson, ProviderConfig.class);
                    if (old.models() != null) {
                        for (Map.Entry<String, ModelEntry> e : models.entrySet()) {
                            ModelEntry m = e.getValue();
                            if (m != null && m.credential() != null && m.credential().contains("***")) {
                                ModelEntry prev = old.models().get(e.getKey());
                                if (prev != null) {
                                    e.setValue(m.withCredential(prev.credential()));
                                }
                            }
                        }
                    }
                } catch (Exception ignored) {
                    // ignore unparseable existing config
                }
            }
            String active = in.activeModel() != null ? in.activeModel() : "";
            return mapper.writeValueAsString(new ProviderConfig(active, models));
        } catch (Exception e) {
            throw new IllegalArgumentException("invalid provider config json", e);
        }
    }

    public void validateAndProbe(String key, String rawJson) {
        ProviderConfig cfg = parseForKey(key, rawJson);
        for (Map.Entry<String, ModelEntry> e : cfg.models().entrySet()) {
            validateModel(key, e.getKey(), e.getValue());
        }
        String active = cfg.activeModel() == null ? "" : cfg.activeModel();
        if (active.isEmpty()) {
            if (KEY_LLM.equals(key)) {
                return;
            }
            throw new IllegalArgumentException("active_model is empty");
        }
        ModelEntry activeEntry = cfg.models().get(active);
        if (activeEntry == null) {
            throw new IllegalArgumentException("active_model \"" + active + "\" is not in models");
        }
        probeModel(key, active, activeEntry);
    }

    public List<String> listRemoteModels(
            String endpoint, String credential, String modelKey, String existingJson) {
        String ep = endpoint == null ? "" : endpoint.trim();
        if (ep.isEmpty()) {
            throw new IllegalArgumentException("endpoint is empty");
        }
        validateHttpUrl(ep, "endpoint");
        String resolvedCred = credential == null ? "" : credential.trim();
        if (resolvedCred.contains("***")) {
            resolvedCred = "";
            if (modelKey != null && !modelKey.isEmpty() && existingJson != null && !existingJson.isBlank()) {
                try {
                    ProviderConfig old = mapper.readValue(existingJson, ProviderConfig.class);
                    if (old.models() != null && old.models().containsKey(modelKey)) {
                        String prev = old.models().get(modelKey).credential();
                        if (prev != null) {
                            resolvedCred = prev;
                        }
                    }
                } catch (Exception ignored) {
                    // fall through with empty credential
                }
            }
        }
        String base = openAiBaseUrl(ep);
        JsonNode root = getJson(base + "/models", resolvedCred, "probe " + base + "/models");
        Set<String> seen = new LinkedHashSet<>();
        JsonNode data = root.path("data");
        if (data.isArray()) {
            for (JsonNode item : data) {
                String id = item.path("id").asText("").trim();
                if (!id.isEmpty()) {
                    seen.add(id);
                }
            }
        }
        List<String> ids = new ArrayList<>(seen);
        Collections.sort(ids);
        return ids;
    }

    public ResolvedModel resolveVisual(String pinnedSpace) {
        String raw = sysConfig.getRaw(KEY_VISUAL)
                .orElseThrow(() -> new IllegalStateException("providers: read " + KEY_VISUAL + ": not found"));
        ProviderConfig cfg = parseForKey(KEY_VISUAL, raw);
        String space = (pinnedSpace != null && !pinnedSpace.isEmpty()) ? pinnedSpace : cfg.activeModel();
        ModelEntry entry = cfg.models().get(space);
        if (entry == null) {
            throw new IllegalStateException("providers: visual space \"" + space + "\" is not in models");
        }
        int dim = entry.dim() > 0 ? entry.dim() : DEFAULT_DIM;
        String modelName = (entry.model() != null && !entry.model().isEmpty()) ? entry.model() : space;
        return new ResolvedModel(
                space,
                entry.driver(),
                entry.endpoint(),
                entry.credential() == null ? "" : entry.credential(),
                modelName,
                dim,
                entry.effectiveBatchSize(),
                entry.vision());
    }

    public Optional<ResolvedModel> resolveVisualOptional(String pinnedSpace) {
        try {
            return Optional.of(resolveVisual(pinnedSpace));
        } catch (Exception e) {
            return Optional.empty();
        }
    }

    public ResolvedModel resolveAsr() {
        ActiveSelection sel = loadActive(KEY_ASR);
        ModelEntry entry = sel.entry();
        return new ResolvedModel(
                sel.active(),
                entry.driver(),
                entry.endpoint(),
                "",
                entry.model() == null ? "" : entry.model(),
                0,
                0,
                false);
    }

    public Optional<ResolvedModel> resolveLlm() {
        Optional<String> raw = sysConfig.getRaw(KEY_LLM);
        if (raw.isEmpty()) {
            return Optional.empty();
        }
        try {
            ProviderConfig cfg = parseForKey(KEY_LLM, raw.get());
            if (cfg.activeModel() == null || cfg.activeModel().isEmpty()) {
                return Optional.empty();
            }
            ModelEntry entry = cfg.models().get(cfg.activeModel());
            if (entry == null) {
                return Optional.empty();
            }
            String modelName = (entry.model() != null && !entry.model().isEmpty())
                    ? entry.model()
                    : cfg.activeModel();
            return Optional.of(new ResolvedModel(
                    cfg.activeModel(),
                    entry.driver(),
                    entry.endpoint(),
                    entry.credential() == null ? "" : entry.credential(),
                    modelName,
                    0,
                    0,
                    entry.vision()));
        } catch (Exception e) {
            return Optional.empty();
        }
    }

    public boolean isLlmConfigured() {
        return resolveLlm().isPresent();
    }

    public boolean isLlmVision() {
        return resolveLlm().map(ResolvedModel::vision).orElse(false);
    }

    /**
     * Reports whether the active LLM supports vision input and summary contact-sheet
     * resampling is enabled ({@code summary.sprite.max_sheets > 0}), allowing vision-only
     * summaries when a video has no subtitles.
     */
    public boolean isLlmVisionSpriteEnabled() {
        return isLlmVision() && sysConfig.getInt("summary.sprite", "max_sheets", 18) > 0;
    }

    public String llmName() {
        return resolveLlm().map(ResolvedModel::model).orElse("");
    }

    public List<String> visualSpaces() {
        Optional<String> raw = sysConfig.getRaw(KEY_VISUAL);
        if (raw.isEmpty()) {
            return List.of();
        }
        try {
            ProviderConfig cfg = parseForKey(KEY_VISUAL, raw.get());
            List<String> out = new ArrayList<>();
            if (cfg.activeModel() != null && !cfg.activeModel().isEmpty()) {
                out.add(cfg.activeModel());
            }
            List<String> rest = new ArrayList<>();
            for (String key : cfg.models().keySet()) {
                if (!key.equals(cfg.activeModel())) {
                    rest.add(key);
                }
            }
            Collections.sort(rest);
            out.addAll(rest);
            return out;
        } catch (Exception e) {
            return List.of();
        }
    }

    public boolean hasVisualSpace(String space) {
        if (space == null || space.isEmpty()) {
            return false;
        }
        return sysConfig.getRaw(KEY_VISUAL)
                .map(raw -> {
                    try {
                        ProviderConfig cfg = parseForKey(KEY_VISUAL, raw);
                        return cfg.models().containsKey(space);
                    } catch (Exception e) {
                        return false;
                    }
                })
                .orElse(false);
    }

    public String resolveVisualState(
            String visualStatus, String visualModel, String activeSpace, boolean activeOk) {
        if (!"READY".equals(visualStatus)) {
            return (visualStatus == null || visualStatus.isEmpty()) ? "PENDING" : visualStatus;
        }
        if (!activeOk
                || visualModel == null
                || visualModel.isEmpty()
                || !visualModel.equals(activeSpace)
                || !hasVisualSpace(visualModel)) {
            return "OUTDATED";
        }
        return "READY";
    }

    private record ActiveSelection(String active, ModelEntry entry) {}

    private ActiveSelection loadActive(String key) {
        String raw = sysConfig.getRaw(key)
                .orElseThrow(() -> new IllegalStateException("providers: read " + key + ": not found"));
        ProviderConfig cfg = parseForKey(key, raw);
        String active = cfg.activeModel() == null ? "" : cfg.activeModel();
        if (active.isEmpty()) {
            throw new IllegalStateException("providers: " + key + " active_model is empty");
        }
        ModelEntry entry = cfg.models().get(active);
        if (entry == null) {
            throw new IllegalStateException("providers: " + key + " active_model \"" + active + "\" is not in models");
        }
        return new ActiveSelection(active, entry);
    }

    private ProviderConfig parseForKey(String key, String rawJson) {
        ProviderConfig cfg;
        try {
            cfg = mapper.readValue(rawJson, ProviderConfig.class);
        } catch (Exception e) {
            throw new IllegalArgumentException(e.getMessage(), e);
        }
        if (cfg.models() == null) {
            throw new IllegalArgumentException("models is required");
        }
        if (!KEY_LLM.equals(key) && (cfg.activeModel() == null || cfg.activeModel().isEmpty())) {
            throw new IllegalArgumentException("active_model is empty");
        }
        return cfg;
    }

    private void validateModel(String key, String name, ModelEntry m) {
        if (m == null || m.driver() == null || m.driver().isEmpty()) {
            throw new IllegalArgumentException("model \"" + name + "\" has no driver");
        }
        if (!allowedDriver(key, m.driver())) {
            throw new IllegalArgumentException(
                    "model \"" + name + "\" driver \"" + m.driver() + "\" is not allowed for " + key);
        }
        if (m.endpoint() == null || m.endpoint().isEmpty()) {
            throw new IllegalArgumentException("model \"" + name + "\" needs an endpoint");
        }
        validateHttpUrl(m.endpoint(), "model \"" + name + "\" endpoint");
        if (KEY_VISUAL.equals(key) && m.dim() > 0 && !VALID_DIMS.contains(m.dim())) {
            throw new IllegalArgumentException(
                    "model \"" + name + "\" dim " + m.dim() + " is not one of 64/128/256/512/1024/2048");
        }
    }

    private static void validateHttpUrl(String rawUrl, String label) {
        try {
            URI u = URI.create(rawUrl);
            if ((!"http".equalsIgnoreCase(u.getScheme()) && !"https".equalsIgnoreCase(u.getScheme()))
                    || u.getHost() == null
                    || u.getHost().isEmpty()) {
                throw new IllegalArgumentException(label + " \"" + rawUrl + "\" is not an http(s) URL");
            }
        } catch (IllegalArgumentException e) {
            if (e.getMessage() != null && e.getMessage().contains("is not an http(s) URL")) {
                throw e;
            }
            throw new IllegalArgumentException(label + " \"" + rawUrl + "\" is not an http(s) URL", e);
        }
    }

    private static boolean allowedDriver(String key, String driver) {
        return switch (key) {
            case KEY_ASR -> DRIVER_LOCAL_PYTHON.equals(driver);
            case KEY_VISUAL -> DRIVER_LOCAL_PYTHON.equals(driver)
                    || DRIVER_OPENAI_COMPAT.equals(driver)
                    || DRIVER_BAILIAN.equals(driver);
            case KEY_LLM -> DRIVER_OPENAI_COMPAT.equals(driver);
            default -> false;
        };
    }

    private void probeModel(String key, String name, ModelEntry m) {
        if (DRIVER_LOCAL_PYTHON.equals(m.driver())) {
            String base = m.endpoint();
            while (base.endsWith("/")) {
                base = base.substring(0, base.length() - 1);
            }
            JsonNode out = getJson(base + "/readyz", m.credential(), "model \"" + name + "\" probe " + base + "/readyz");
            String servedModel = out.path("model").asText("");
            if (m.model() != null && !m.model().isEmpty()) {
                if (servedModel.isEmpty()) {
                    throw new IllegalArgumentException(
                            "model \"" + name + "\" endpoint /readyz did not report a model, config says \""
                                    + m.model() + "\"");
                }
                if (!servedModel.equals(m.model())) {
                    throw new IllegalArgumentException(
                            "model \"" + name + "\" endpoint serves \"" + servedModel
                                    + "\", config says \"" + m.model() + "\"");
                }
            }
            if (KEY_VISUAL.equals(key) && m.dim() > 0 && out.path("mrl_dims").isArray() && !out.path("mrl_dims").isEmpty()) {
                boolean offered = false;
                List<Integer> dims = new ArrayList<>();
                for (JsonNode d : out.path("mrl_dims")) {
                    int val = d.asInt();
                    dims.add(val);
                    if (val == m.dim()) {
                        offered = true;
                    }
                }
                if (!offered) {
                    throw new IllegalArgumentException(
                            "model \"" + name + "\" dim " + m.dim() + " is not offered by the endpoint " + dims);
                }
            }
            return;
        }

        String base = openAiBaseUrl(m.endpoint());
        JsonNode out = getJson(base + "/models", m.credential(), "model \"" + name + "\" probe " + base + "/models");
        if (m.model() != null && !m.model().isEmpty()) {
            boolean found = false;
            JsonNode data = out.path("data");
            if (data.isArray()) {
                for (JsonNode item : data) {
                    String id = item.path("id").asText("");
                    if (id.equals(m.model()) || id.endsWith("/" + m.model())) {
                        found = true;
                        break;
                    }
                }
            }
            if (!found) {
                throw new IllegalArgumentException(
                        "model \"" + name + "\" endpoint does not offer \"" + m.model() + "\"");
            }
        }
    }

    private JsonNode getJson(String url, String credential, String errorPrefix) {
        try {
            HttpRequest.Builder req = HttpRequest.newBuilder(URI.create(url))
                    .timeout(PROBE_TIMEOUT)
                    .GET();
            if (credential != null && !credential.isEmpty()) {
                req.header("Authorization", "Bearer " + credential);
            }
            HttpResponse<InputStream> resp = httpClient.send(req.build(), HttpResponse.BodyHandlers.ofInputStream());
            byte[] raw;
            try (InputStream in = resp.body()) {
                raw = in.readNBytes(MAX_PROBE_BYTES + 1);
            }
            if (resp.statusCode() != 200) {
                throw new IllegalArgumentException(errorPrefix + ": status " + resp.statusCode());
            }
            if (raw.length > MAX_PROBE_BYTES) {
                throw new IllegalArgumentException(errorPrefix + ": response too large");
            }
            return mapper.readTree(new String(raw, StandardCharsets.UTF_8));
        } catch (IllegalArgumentException e) {
            throw e;
        } catch (Exception e) {
            throw new IllegalArgumentException(errorPrefix + ": " + e.getMessage(), e);
        }
    }

    private Optional<String> stripLegacyStub(String key, String rawJson) {
        try {
            ProviderConfig cfg = mapper.readValue(rawJson, ProviderConfig.class);
            if (cfg.models() == null) {
                return Optional.empty();
            }
            Map<String, ModelEntry> next = new LinkedHashMap<>();
            String active = cfg.activeModel() == null ? "" : cfg.activeModel();
            boolean changed = false;
            for (Map.Entry<String, ModelEntry> e : cfg.models().entrySet()) {
                if (e.getValue() != null && "stub".equals(e.getValue().driver())) {
                    if (e.getKey().equals(active)) {
                        active = "";
                    }
                    changed = true;
                    continue;
                }
                next.put(e.getKey(), e.getValue());
            }
            if (!changed) {
                return Optional.empty();
            }
            if (!KEY_LLM.equals(key) && active.isEmpty() && next.isEmpty()) {
                return Optional.of(DEFAULTS.get(key));
            }
            return Optional.of(mapper.writeValueAsString(new ProviderConfig(active, next)));
        } catch (Exception e) {
            return Optional.empty();
        }
    }
}
