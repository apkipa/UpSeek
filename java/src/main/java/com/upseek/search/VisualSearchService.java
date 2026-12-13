package com.upseek.search;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UrlRules;
import com.upseek.dal.repo.VideoRepository.SearchVideoRow;
import com.upseek.search.QdrantGateway.ScoredFrame;
import com.upseek.search.SearchModels.Filters;
import com.upseek.search.SearchModels.VisualHit;
import com.upseek.search.SearchModels.VisualRequest;
import com.upseek.search.SearchModels.VisualResult;
import com.upseek.search.SearchModels.VisualVideo;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import com.upseek.system.config.ConfigController;
import com.upseek.system.config.SysConfigService;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionException;
import java.util.concurrent.ConcurrentHashMap;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.core.RedisCallback;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;

/**
 * Visual search service (text / image / image+text) backed by Qdrant 1.20 gRPC,
 * {@link VisualEmbedClient}, 24h little-endian float32 query embedding cache with
 * in-process singleflight, and 5m grouped hit cache.
 */
@Service
public class VisualSearchService {

    private static final Duration SEARCH_CACHE_TTL = Duration.ofMinutes(5);
    private static final long EMB_TTL_SECONDS = Duration.ofHours(24).toSeconds();
    private static final HexFormat HEX = HexFormat.of();

    record VisualPrompts(String text, String image, String imageText) {
        VisualPrompts normalized() {
            return new VisualPrompts(
                    text == null ? "" : text.trim(),
                    image == null ? "" : image.trim(),
                    imageText == null ? "" : imageText.trim());
        }

        String version() {
            VisualPrompts n = normalized();
            try {
                MessageDigest md = MessageDigest.getInstance("SHA-256");
                byte[] sum = md.digest((n.text() + "\n" + n.image() + "\n" + n.imageText())
                        .getBytes(StandardCharsets.UTF_8));
                return HEX.formatHex(sum, 0, 4);
            } catch (Exception e) {
                throw new IllegalStateException(e);
            }
        }
    }

    record VisualGroup(long videoItemId, double score, List<VisualHit> hits) {}

    private final QdrantGateway qdrant;
    private final VisualEmbedClient embedClient;
    private final SearchService searchService;
    private final S3StorageService storage;
    private final StringRedisTemplate cacheRedis;
    private final SysConfigService sysConfig;
    private final AiProviderService aiProviders;
    private final ObjectMapper mapper;
    private final ConcurrentHashMap<String, CompletableFuture<float[]>> inflight = new ConcurrentHashMap<>();

    public VisualSearchService(
            QdrantGateway qdrant,
            VisualEmbedClient embedClient,
            SearchService searchService,
            S3StorageService storage,
            @Qualifier("cacheRedisTemplate") StringRedisTemplate cacheRedis,
            SysConfigService sysConfig,
            AiProviderService aiProviders,
            ObjectMapper mapper) {
        this.qdrant = qdrant;
        this.embedClient = embedClient;
        this.searchService = searchService;
        this.storage = storage;
        this.cacheRedis = cacheRedis;
        this.sysConfig = sysConfig;
        this.aiProviders = aiProviders;
        this.mapper = mapper;
    }

    public VisualResult query(VisualRequest req) {
        String text = req.text() == null ? "" : req.text().trim();
        int page = Math.max(1, req.page());
        byte[] imageBytes = null;
        String imageUri = "";
        if (req.image() != null && !req.image().isBlank()) {
            imageBytes = embedClient.decodeQueryImage(req.image());
            imageUri = embedClient.prepareQueryImage(imageBytes);
        }
        if ((imageBytes == null || imageBytes.length == 0) && text.isEmpty()) {
            return new VisualResult(List.of(), 0, page, SearchModels.VIDEOS_PER_PAGE);
        }

        ResolvedModel model = aiProviders.resolveVisual(null);
        VisualPrompts prompts = loadPrompts();
        String ver = prompts.version();
        String digest = VisualEmbedClient.queryDigest(imageBytes, text);
        String embKey = "upseek:emb:q:" + ver + ":" + model.space() + ":" + digest;
        float[] vec = cachedEmbedding(embKey, model, prompts, imageUri, text);

        int limit = sysConfig.getInt("search.visual.k", "k", ConfigController.DEFAULT_VISUAL_K);
        Filters filters = req.safeFilters();
        String cacheKey = "upseek:search:visual:"
                + ver
                + ":"
                + model.space()
                + ":"
                + limit
                + ":"
                + digest
                + ":"
                + filtersDigest(filters);
        List<VisualGroup> groups = cachedVisualGroups(cacheKey, model.space(), vec, filters, limit);
        int[] bounds = SearchModels.pageBounds(groups.size(), page);
        List<VisualVideo> items = attachMeta(groups.subList(bounds[0], bounds[1]));
        return new VisualResult(items, groups.size(), page, SearchModels.VIDEOS_PER_PAGE);
    }

    public void removeVideo(long videoId, String... extraSpaces) {
        Set<String> spaces = new LinkedHashSet<>(aiProviders.visualSpaces());
        if (extraSpaces != null) {
            for (String sp : extraSpaces) {
                if (sp != null && !sp.isBlank()) {
                    spaces.add(sp);
                }
            }
        }
        RuntimeException firstErr = null;
        for (String sp : spaces) {
            try {
                qdrant.deleteByVideoId(sp, videoId);
            } catch (RuntimeException e) {
                if (firstErr == null) {
                    firstErr = e;
                }
            }
        }
        if (firstErr != null) {
            throw firstErr;
        }
    }

    private VisualPrompts loadPrompts() {
        String text = ConfigController.DEFAULT_VISUAL_TEXT_PROMPT;
        String image = ConfigController.DEFAULT_VISUAL_IMAGE_PROMPT;
        String imageText = ConfigController.DEFAULT_VISUAL_IMAGE_TEXT_PROMPT;
        JsonNode node = sysConfig.getJson(ConfigController.KEY_VISUAL_PROMPTS).orElse(null);
        if (node != null && node.isObject()) {
            if (node.has("text") && node.get("text").isTextual()) {
                text = node.get("text").asText();
            }
            if (node.has("image") && node.get("image").isTextual()) {
                image = node.get("image").asText();
            }
            if (node.has("image_text") && node.get("image_text").isTextual()) {
                imageText = node.get("image_text").asText();
            }
        }
        return new VisualPrompts(text, image, imageText).normalized();
    }

    private float[] cachedEmbedding(
            String key, ResolvedModel model, VisualPrompts prompts, String imageUri, String text) {
        float[] hit = readEmbedding(key, model.dim());
        if (hit != null) {
            return hit;
        }
        CompletableFuture<float[]> created = new CompletableFuture<>();
        CompletableFuture<float[]> existing = inflight.putIfAbsent(key, created);
        if (existing != null) {
            try {
                return existing.join();
            } catch (CompletionException ce) {
                if (ce.getCause() instanceof RuntimeException re) {
                    throw re;
                }
                throw ce;
            }
        }
        try {
            float[] recheck = readEmbedding(key, model.dim());
            if (recheck != null) {
                created.complete(recheck);
                return recheck;
            }
            float[] vec;
            if (!imageUri.isEmpty() && !text.isEmpty()) {
                vec = embedClient.embedImage(model, imageUri, formatTextPrompt(prompts.imageText(), text));
            } else if (!imageUri.isEmpty()) {
                vec = embedClient.embedImage(model, imageUri, prompts.image().trim());
            } else {
                vec = embedClient.embedText(model, formatTextPrompt(prompts.text(), text));
            }
            writeEmbedding(key, vec);
            created.complete(vec);
            return vec;
        } catch (Throwable t) {
            created.completeExceptionally(t);
            if (t instanceof RuntimeException re) {
                throw re;
            }
            throw new IllegalStateException(t);
        } finally {
            inflight.remove(key, created);
        }
    }

    private List<VisualGroup> cachedVisualGroups(
            String key, String space, float[] vec, Filters filters, int limit) {
        if (cacheRedis != null) {
            try {
                String raw = cacheRedis.opsForValue().get(key);
                if (raw != null) {
                    return mapper.readValue(raw, new TypeReference<>() {});
                }
            } catch (Exception ignored) {
                // miss
            }
        }
        List<ScoredFrame> frames = qdrant.query(space, vec, filters, limit);
        if (frames.isEmpty()) {
            return List.of();
        }
        Map<Long, List<VisualHit>> hitsByVideo = new LinkedHashMap<>();
        Map<Long, Double> scoreByVideo = new LinkedHashMap<>();
        for (ScoredFrame f : frames) {
            long vid = f.payload().videoItemId();
            VisualHit hit = new VisualHit(f.payload().repSec(), f.payload().intervals(), f.score(), null);
            hitsByVideo.computeIfAbsent(vid, k -> new ArrayList<>()).add(hit);
            scoreByVideo.merge(vid, f.score(), Math::max);
        }
        List<VisualGroup> groups = new ArrayList<>(hitsByVideo.size());
        for (Map.Entry<Long, List<VisualHit>> e : hitsByVideo.entrySet()) {
            List<VisualHit> list = e.getValue();
            list.sort(Comparator.comparingDouble(VisualHit::score).reversed());
            groups.add(new VisualGroup(e.getKey(), scoreByVideo.get(e.getKey()), list));
        }
        groups.sort((a, b) -> {
            int cmp = Double.compare(b.score(), a.score());
            return cmp != 0 ? cmp : Long.compare(b.videoItemId(), a.videoItemId());
        });
        if (groups.size() > SearchModels.MAX_VIDEOS) {
            groups = groups.subList(0, SearchModels.MAX_VIDEOS);
        }
        if (cacheRedis != null) {
            try {
                cacheRedis.opsForValue().set(key, mapper.writeValueAsString(groups), SEARCH_CACHE_TTL);
            } catch (Exception ignored) {
                // ignore
            }
        }
        return groups;
    }

    private List<VisualVideo> attachMeta(List<VisualGroup> groups) {
        if (groups.isEmpty()) {
            return List.of();
        }
        List<Long> ids = groups.stream().map(VisualGroup::videoItemId).toList();
        Map<Long, SearchVideoRow> rows = searchService.loadVideoRows(ids, null);
        Instant now = Instant.now();
        List<VisualVideo> out = new ArrayList<>(groups.size());
        for (VisualGroup g : groups) {
            SearchVideoRow row = rows.get(g.videoItemId());
            if (row == null) {
                continue;
            }
            List<VisualHit> hits = g.hits().stream()
                    .map(h -> h.withJumpUrl(UrlRules.renderJumpUrl(row.platform(), row.sourceUrl(), (int) h.repSec())))
                    .toList();
            out.add(new VisualVideo(
                    g.videoItemId(),
                    row.creatorId(),
                    row.title(),
                    row.partTitle(),
                    row.ingestMode(),
                    row.creatorName(),
                    row.platform(),
                    presign(row.coverKey(), now),
                    presign(row.spriteKey(), now),
                    row.durationSec(),
                    row.pubTime(),
                    row.sourceUrl(),
                    row.mediaStatus(),
                    g.score(),
                    hits));
        }
        return out;
    }

    private String presign(String key, Instant now) {
        return (storage == null || key == null || key.isEmpty()) ? "" : storage.presignGet(key, now);
    }

    private float[] readEmbedding(String key, int expectedDim) {
        if (cacheRedis == null) {
            return null;
        }
        try {
            byte[] raw = cacheRedis.execute((RedisCallback<byte[]>)
                    conn -> conn.stringCommands().get(key.getBytes(StandardCharsets.UTF_8)));
            return decodeEmbedding(raw, expectedDim);
        } catch (Exception e) {
            return null;
        }
    }

    private void writeEmbedding(String key, float[] vec) {
        if (cacheRedis == null || vec == null || vec.length == 0) {
            return;
        }
        try {
            byte[] encoded = encodeEmbedding(vec);
            cacheRedis.execute((RedisCallback<Void>) conn -> {
                conn.stringCommands().setEx(key.getBytes(StandardCharsets.UTF_8), EMB_TTL_SECONDS, encoded);
                return null;
            });
        } catch (Exception ignored) {
            // fail-open
        }
    }

    static byte[] encodeEmbedding(float[] vec) {
        ByteBuffer bb = ByteBuffer.allocate(vec.length * 4).order(ByteOrder.LITTLE_ENDIAN);
        for (float v : vec) {
            bb.putFloat(v);
        }
        return bb.array();
    }

    static float[] decodeEmbedding(byte[] raw, int expectedDim) {
        if (raw == null || raw.length == 0 || (raw.length % 4) != 0) {
            return null;
        }
        if (expectedDim > 0 && raw.length != expectedDim * 4) {
            return null;
        }
        ByteBuffer bb = ByteBuffer.wrap(raw).order(ByteOrder.LITTLE_ENDIAN);
        float[] vec = new float[raw.length / 4];
        for (int i = 0; i < vec.length; i++) {
            vec[i] = bb.getFloat();
        }
        return vec;
    }

    static String formatTextPrompt(String prompt, String text) {
        String p = prompt == null ? "" : prompt.trim();
        return p.isEmpty() ? text : p + " " + text;
    }

    private String filtersDigest(Filters f) {
        try {
            byte[] json = mapper.writeValueAsBytes(f);
            return HEX.formatHex(MessageDigest.getInstance("SHA-256").digest(json));
        } catch (Exception e) {
            return "";
        }
    }
}
