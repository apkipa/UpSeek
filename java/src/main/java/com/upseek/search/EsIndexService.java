package com.upseek.search;

import co.elastic.clients.elasticsearch.ElasticsearchClient;
import co.elastic.clients.elasticsearch._types.ElasticsearchException;
import co.elastic.clients.elasticsearch._types.Refresh;
import co.elastic.clients.elasticsearch._types.aggregations.FiltersBucket;
import co.elastic.clients.elasticsearch._types.mapping.IndexOptions;
import co.elastic.clients.elasticsearch._types.query_dsl.BoolQuery;
import co.elastic.clients.elasticsearch._types.query_dsl.Query;
import co.elastic.clients.elasticsearch.core.BulkResponse;
import co.elastic.clients.elasticsearch.core.SearchResponse;
import co.elastic.clients.elasticsearch.core.bulk.BulkResponseItem;
import co.elastic.clients.elasticsearch.core.search.Hit;
import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UrlRules;
import com.upseek.dal.mapper.VideoItemMapper;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.EsMetaSyncRow;
import com.upseek.dal.repo.VideoRepository.EsSubtitleSyncRow;
import com.upseek.search.SearchModels.Filters;
import com.upseek.search.SearchModels.SubtitleDoc;
import com.upseek.search.SearchModels.SubtitleSegment;
import com.upseek.search.SearchModels.VideoMetaIndexInfo;
import com.upseek.search.SubtitleReranker.IdfFunc;
import com.upseek.storage.S3StorageService;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Collection;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;
import net.javacrumbs.shedlock.spring.annotation.SchedulerLock;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.stereotype.Service;

/**
 * Elasticsearch 9.5 index manager & coarse-recall service replacing embedded Bleve.
 * Uses built-in {@code ngram} tokenizers (ng1/ng2/ng3, zero plugins) with two
 * {@link SubtitleNorm#CURRENT_NORM_VERSION}-versioned indices:
 * {@code upseek_video_meta_v{N}} and {@code upseek_subtitle_track_v{N}}.
 */
@Service
public class EsIndexService {

    public static final String INDEX_META = "upseek_video_meta_v" + SubtitleNorm.CURRENT_NORM_VERSION;
    public static final String INDEX_SUBTITLE = "upseek_subtitle_track_v" + SubtitleNorm.CURRENT_NORM_VERSION;
    private static final int MAX_META_IDS = 10000;
    private static final Logger log = LoggerFactory.getLogger(EsIndexService.class);

    private final ElasticsearchClient es;
    private final VideoItemMapper videoMapper;
    private final VideoRepository videoRepo;
    private final S3StorageService storage;
    private final ObjectMapper mapper;
    private final AtomicBoolean indicesReady = new AtomicBoolean(false);

    public EsIndexService(
            ElasticsearchClient es,
            VideoItemMapper videoMapper,
            VideoRepository videoRepo,
            S3StorageService storage,
            ObjectMapper mapper) {
        this.es = es;
        this.videoMapper = videoMapper;
        this.videoRepo = videoRepo;
        this.storage = storage;
        this.mapper = mapper;
    }

    @EventListener(ApplicationReadyEvent.class)
    @SchedulerLock(name = "upseek_es_startup_sync", lockAtMostFor = "PT10M", lockAtLeastFor = "PT5S")
    public void startupSync() {
        try {
            ensureIndices();
            int metaCount = syncMeta();
            int subCount = syncSubtitles(SubtitleNorm.CURRENT_NORM_VERSION);
            if (metaCount > 0 || subCount > 0) {
                log.info("es startup sync finished meta={} subtitles={}", metaCount, subCount);
            }
        } catch (Exception e) {
            log.warn("es startup sync skipped/failed (will retry lazily on writes): {}", e.getMessage());
        }
    }

    public void ensureIndices() throws IOException {
        if (indicesReady.get()) {
            return;
        }
        ensureMetaIndex();
        ensureSubtitleIndex();
        indicesReady.set(true);
    }

    private void ensureMetaIndex() throws IOException {
        if (es.indices().exists(e -> e.index(INDEX_META)).value()) {
            return;
        }
        try {
            es.indices().create(c -> c.index(INDEX_META)
                    .settings(s -> s.numberOfShards("1")
                            .numberOfReplicas("0")
                            .maxResultWindow(MAX_META_IDS)
                            .analysis(a -> a
                                    .tokenizer("ng1", t -> t.definition(d -> d.ngram(n -> n.minGram(1).maxGram(1))))
                                    .tokenizer("ng2", t -> t.definition(d -> d.ngram(n -> n.minGram(2).maxGram(2))))
                                    .tokenizer("ng3", t -> t.definition(d -> d.ngram(n -> n.minGram(3).maxGram(3))))
                                    .analyzer("a_ng1", an -> an.custom(cu -> cu.tokenizer("ng1")))
                                    .analyzer("a_ng2", an -> an.custom(cu -> cu.tokenizer("ng2")))
                                    .analyzer("a_ng3", an -> an.custom(cu -> cu.tokenizer("ng3")))))
                    .mappings(m -> m
                            .properties("video_item_id", p -> p.long_(l -> l))
                            .properties("creator_id", p -> p.long_(l -> l))
                            .properties("platform", p -> p.keyword(k -> k))
                            .properties("pub_ts", p -> p.long_(l -> l))
                            .properties("parts", p -> p.text(t -> t
                                    .index(false)
                                    .positionIncrementGap(100)
                                    .fields("g1", f -> f.text(tf -> tf.analyzer("a_ng1").positionIncrementGap(100)))
                                    .fields("mg2", f -> f.text(tf -> tf.analyzer("a_ng2").positionIncrementGap(100)))
                                    .fields("mg3", f -> f.text(tf -> tf.analyzer("a_ng3").positionIncrementGap(100)))))));
        } catch (ElasticsearchException e) {
            if (!isAlreadyExists(e)) {
                throw e;
            }
        }
    }

    private void ensureSubtitleIndex() throws IOException {
        if (es.indices().exists(e -> e.index(INDEX_SUBTITLE)).value()) {
            return;
        }
        try {
            es.indices().create(c -> c.index(INDEX_SUBTITLE)
                    .settings(s -> s.numberOfShards("1")
                            .numberOfReplicas("0")
                            .analysis(a -> a
                                    .tokenizer("ng1", t -> t.definition(d -> d.ngram(n -> n.minGram(1).maxGram(1))))
                                    .tokenizer("ng2", t -> t.definition(d -> d.ngram(n -> n.minGram(2).maxGram(2))))
                                    .tokenizer("ng3", t -> t.definition(d -> d.ngram(n -> n.minGram(3).maxGram(3))))
                                    .analyzer("a_ng1", an -> an.custom(cu -> cu.tokenizer("ng1")))
                                    .analyzer("a_ng2", an -> an.custom(cu -> cu.tokenizer("ng2")))
                                    .analyzer("a_ng3", an -> an.custom(cu -> cu.tokenizer("ng3")))))
                    .mappings(m -> m
                            .properties("video_item_id", p -> p.long_(l -> l))
                            .properties("track", p -> p.keyword(k -> k))
                            .properties("creator_id", p -> p.long_(l -> l))
                            .properties("platform", p -> p.keyword(k -> k))
                            .properties("pub_ts", p -> p.long_(l -> l))
                            .properties("norm_seq", p -> p.text(t -> t
                                    .index(false)
                                    .fields("g1", f -> f.text(tf -> tf.analyzer("a_ng1").indexOptions(IndexOptions.Freqs)))
                                    .fields("g2", f -> f.text(tf -> tf.analyzer("a_ng2").indexOptions(IndexOptions.Freqs)))
                                    .fields("g3", f -> f.text(tf -> tf.analyzer("a_ng3").indexOptions(IndexOptions.Freqs)))))));
        } catch (ElasticsearchException e) {
            if (!isAlreadyExists(e)) {
                throw e;
            }
        }
    }

    public void indexMeta(
            long videoId,
            String title,
            String partTitle,
            String sourceUrl,
            List<String> tags,
            VideoMetaIndexInfo info) {
        try {
            ensureIndices();
            List<String> tokens = UrlRules.searchTokens(sourceUrl);
            Set<String> seen = new LinkedHashSet<>();
            addNormalized(seen, title);
            addNormalized(seen, partTitle);
            if (tags != null) {
                for (String tag : tags) {
                    addNormalized(seen, tag);
                }
            }
            if (!tokens.isEmpty()) {
                for (String tok : tokens) {
                    addNormalized(seen, tok);
                }
            } else {
                addNormalized(seen, sourceUrl);
            }

            Map<String, Object> doc = new LinkedHashMap<>();
            doc.put("video_item_id", videoId);
            doc.put("creator_id", info.creatorId());
            doc.put("platform", info.platform() == null ? "" : info.platform());
            doc.put("pub_ts", info.pubTs());
            doc.put("parts", new ArrayList<>(seen));

            es.index(i -> i.index(INDEX_META).id(String.valueOf(videoId)).document(doc).refresh(Refresh.True));

            // Guard against concurrent delete resurrection (DESIGN_v2 §6.2)
            if (videoMapper.selectById(videoId) == null) {
                deleteVideo(videoId);
            }
        } catch (Exception e) {
            throw new IllegalStateException("ES indexMeta video=" + videoId + " failed: " + e.getMessage(), e);
        }
    }

    public void indexSubtitles(long videoId, int normVersion) {
        try {
            ensureIndices();
            Optional<EsSubtitleSyncRow> optRow = videoRepo.findSubtitleSyncRow(videoId);
            if (optRow.isEmpty()) {
                deleteSubtitleDocs(videoId);
                return;
            }
            EsSubtitleSyncRow row = optRow.get();
            long creatorId = row.creatorId();
            String platform = row.platform();
            long pubTs = row.pubTs();
            String ccStatus = row.ccStatus();
            String ccKey = row.ccKey();
            String asrStatus = row.asrStatus();
            String asrKey = row.asrKey();

            syncSingleTrack(videoId, "cc", ccStatus, ccKey, creatorId, platform, pubTs);
            syncSingleTrack(videoId, "asr", asrStatus, asrKey, creatorId, platform, pubTs);

            if ("READY".equals(ccStatus)
                    || "READY".equals(asrStatus)
                    || (!"PENDING".equals(ccStatus) && !"PENDING".equals(asrStatus))) {
                videoRepo.updateNormVersion(videoId, normVersion);
            }

            if (videoMapper.selectById(videoId) == null) {
                deleteVideo(videoId);
            }
        } catch (Exception e) {
            throw new IllegalStateException("ES indexSubtitles video=" + videoId + " failed: " + e.getMessage(), e);
        }
    }

    private void syncSingleTrack(
            long videoId,
            String track,
            String status,
            String key,
            long creatorId,
            String platform,
            long pubTs)
            throws IOException {
        String docId = videoId + ":" + track;
        if (!"READY".equals(status) || key == null || key.isEmpty()) {
            deleteQuietly(INDEX_SUBTITLE, docId);
            return;
        }
        byte[] raw = storage.getBytes(key);
        List<SubtitleSegment> segs = mapper.readValue(raw, new TypeReference<>() {});
        SubtitleDoc doc = SubtitleNorm.buildDoc(videoId, track, segs);
        if (doc.normSeq().isEmpty()) {
            deleteQuietly(INDEX_SUBTITLE, docId);
            return;
        }
        Map<String, Object> esDoc = new LinkedHashMap<>();
        esDoc.put("video_item_id", videoId);
        esDoc.put("track", track);
        esDoc.put("creator_id", creatorId);
        esDoc.put("platform", platform);
        esDoc.put("pub_ts", pubTs);
        esDoc.put("norm_seq", doc.normSeq());
        es.index(i -> i.index(INDEX_SUBTITLE).id(docId).document(esDoc).refresh(Refresh.True));
    }

    public void deleteVideo(long videoId) {
        String vidStr = String.valueOf(videoId);
        try {
            BulkResponse resp = es.bulk(b -> b.refresh(Refresh.True)
                    .operations(op -> op.delete(d -> d.index(INDEX_META).id(vidStr)))
                    .operations(op -> op.delete(d -> d.index(INDEX_SUBTITLE).id(vidStr + ":cc")))
                    .operations(op -> op.delete(d -> d.index(INDEX_SUBTITLE).id(vidStr + ":asr"))));
            if (resp.errors()) {
                for (BulkResponseItem item : resp.items()) {
                    if (item.error() != null && item.status() != 404) {
                        log.warn(
                                "ES bulk delete index={} id={} status={} err={}",
                                item.index(),
                                item.id(),
                                item.status(),
                                item.error().reason());
                    }
                }
            }
        } catch (Exception e) {
            log.warn("ES bulk delete video={} err={}", videoId, e.getMessage());
        }
    }

    private void deleteSubtitleDocs(long videoId) {
        String vidStr = String.valueOf(videoId);
        try {
            BulkResponse resp = es.bulk(b -> b.refresh(Refresh.True)
                    .operations(op -> op.delete(d -> d.index(INDEX_SUBTITLE).id(vidStr + ":cc")))
                    .operations(op -> op.delete(d -> d.index(INDEX_SUBTITLE).id(vidStr + ":asr"))));
            if (resp.errors()) {
                for (BulkResponseItem item : resp.items()) {
                    if (item.error() != null && item.status() != 404) {
                        log.warn(
                                "ES bulk delete subtitle index={} id={} status={} err={}",
                                item.index(),
                                item.id(),
                                item.status(),
                                item.error().reason());
                    }
                }
            }
        } catch (Exception e) {
            log.warn("ES bulk delete subtitles video={} err={}", videoId, e.getMessage());
        }
    }

    private void deleteQuietly(String index, String id) {
        try {
            es.delete(d -> d.index(index).id(id).refresh(Refresh.True));
        } catch (ElasticsearchException e) {
            if (e.status() != 404) {
                log.warn("ES delete index={} id={} err={}", index, id, e.getMessage());
            }
        } catch (Exception e) {
            log.warn("ES delete index={} id={} err={}", index, id, e.getMessage());
        }
    }

    public List<String> recallSubtitleTracks(List<String> terms, int limit, Filters filters) {
        try {
            ensureIndices();
            if (filters.videoItemId() != null) {
                List<String> ids = new ArrayList<>(2);
                String trackFilter = filters.safeTrack();
                for (String t : List.of("cc", "asr")) {
                    if (!trackFilter.isEmpty() && !trackFilter.equals(t)) {
                        continue;
                    }
                    String docId = filters.videoItemId() + ":" + t;
                    if (es.exists(e -> e.index(INDEX_SUBTITLE).id(docId)).value()) {
                        ids.add(docId);
                    }
                }
                return ids;
            }

            Set<String> seenTerms = new LinkedHashSet<>();
            List<Query> termClauses = new ArrayList<>();
            for (String t : terms) {
                if (t == null || t.isEmpty() || !seenTerms.add(t)) {
                    continue;
                }
                Query q = buildSubtitleTermQuery(t);
                if (q != null) {
                    termClauses.add(q);
                }
            }
            if (termClauses.isEmpty()) {
                return List.of();
            }

            BoolQuery.Builder root = new BoolQuery.Builder();
            if (termClauses.size() == 1) {
                root.must(termClauses.get(0));
            } else {
                root.must(m -> m.bool(b -> b.should(termClauses).minimumShouldMatch("1")));
            }
            addFilterClauses(root, filters, true);

            SearchResponse<Void> resp = es.search(
                    s -> s.index(INDEX_SUBTITLE)
                            .size(limit)
                            .source(src -> src.fetch(false))
                            .query(root.build()._toQuery()),
                    Void.class);

            List<String> out = new ArrayList<>(resp.hits().hits().size());
            for (Hit<Void> h : resp.hits().hits()) {
                if (h.id() != null) {
                    out.add(h.id());
                }
            }
            return out;
        } catch (Exception e) {
            throw new IllegalStateException("ES recallSubtitleTracks failed: " + e.getMessage(), e);
        }
    }

    public List<Long> recallMetaFiltered(List<String> terms, Filters filters) {
        if (terms == null || terms.isEmpty()) {
            return List.of();
        }
        try {
            ensureIndices();
            BoolQuery.Builder root = new BoolQuery.Builder();
            int added = 0;
            for (String t : terms) {
                if (t == null || t.isEmpty()) {
                    continue;
                }
                int[] cp = t.codePoints().toArray();
                if (cp.length == 1) {
                    String single = new String(cp, 0, 1);
                    root.must(m -> m.term(tq -> tq.field("parts.g1").value(single)));
                } else if (cp.length == 2) {
                    root.must(m -> m.matchPhrase(mp -> mp.field("parts.mg2").query(t)));
                } else {
                    root.must(m -> m.matchPhrase(mp -> mp.field("parts.mg3").query(t)));
                }
                added++;
            }
            if (added == 0) {
                return List.of();
            }
            addFilterClauses(root, filters.withoutTrack(), false);

            SearchResponse<Void> resp = es.search(
                    s -> s.index(INDEX_META)
                            .size(MAX_META_IDS)
                            .source(src -> src.fetch(false))
                            .query(root.build()._toQuery()),
                    Void.class);

            List<Long> ids = new ArrayList<>(resp.hits().hits().size());
            for (Hit<Void> h : resp.hits().hits()) {
                if (h.id() != null) {
                    try {
                        ids.add(Long.parseLong(h.id()));
                    } catch (NumberFormatException ignored) {
                        // skip non-numeric
                    }
                }
            }
            return ids;
        } catch (Exception e) {
            throw new IllegalStateException("ES recallMetaFiltered failed: " + e.getMessage(), e);
        }
    }

    /**
     * Fetches exact corpus document frequency for all unique 1..3-grams in {@code terms}
     * in a single Elasticsearch {@code filters} aggregation round-trip.
     */
    public IdfFunc buildIdfFunc(Collection<String> terms) {
        if (terms == null || terms.isEmpty()) {
            return SubtitleReranker.UNIT_IDF;
        }
        Map<String, Query> gramFilters = new LinkedHashMap<>();
        for (String term : terms) {
            if (term == null || term.isEmpty()) {
                continue;
            }
            int[] cp = term.codePoints().toArray();
            for (int n = 1; n <= 3; n++) {
                String field = "norm_seq.g" + n;
                for (int i = 0; i + n <= cp.length; i++) {
                    String g = new String(cp, i, n);
                    String bucketKey = n + ":" + g;
                    gramFilters.putIfAbsent(bucketKey, Query.of(q -> q.term(tq -> tq.field(field).value(g))));
                }
            }
        }
        if (gramFilters.isEmpty()) {
            return SubtitleReranker.UNIT_IDF;
        }
        try {
            ensureIndices();
            SearchResponse<Void> resp = es.search(
                    s -> s.index(INDEX_SUBTITLE)
                            .size(0)
                            .trackTotalHits(t -> t.enabled(true))
                            .aggregations("df", a -> a.filters(fa -> fa.filters(f -> f.keyed(gramFilters)))),
                    Void.class);
            long totalDocs = resp.hits().total() != null ? resp.hits().total().value() : 0L;
            Map<String, Long> dfMap = new HashMap<>(gramFilters.size());
            if (resp.aggregations() != null && resp.aggregations().containsKey("df")) {
                Map<String, FiltersBucket> buckets = resp.aggregations().get("df").filters().buckets().keyed();
                for (Map.Entry<String, FiltersBucket> e : buckets.entrySet()) {
                    dfMap.put(e.getKey(), e.getValue().docCount());
                }
            }
            return (gram, n) -> {
                if (n < 1 || n > 3) {
                    return 0.0;
                }
                long df = dfMap.getOrDefault(n + ":" + gram, 0L);
                return Math.log(1.0 + (totalDocs + 1.0) / (df + 1.0));
            };
        } catch (Exception e) {
            log.debug("ES IDF lookup failed, falling back to constant IDF: {}", e.getMessage());
            return (gram, n) -> Math.log(2.0);
        }
    }

    public int syncMeta() throws IOException {
        ensureIndices();
        long dbCount = videoRepo.countAll();
        long esCount = es.count(c -> c.index(INDEX_META)).count();
        if (dbCount == esCount) {
            return 0;
        }
        List<EsMetaSyncRow> rows = videoRepo.findAllForEsMetaSync();
        Set<Long> dbIds = new LinkedHashSet<>(rows.size());
        int n = 0;
        for (EsMetaSyncRow r : rows) {
            dbIds.add(r.id());
            List<String> tags = parseTags(r.tagsJson());
            indexMeta(
                    r.id(),
                    r.title(),
                    r.partTitle(),
                    r.sourceUrl(),
                    tags,
                    new VideoMetaIndexInfo(r.creatorId(), r.platform(), r.pubTs()));
            n++;
        }
        // Purge ghost ES meta documents for videos deleted while ES was unreachable so dbCount == esCount converges
        SearchResponse<Void> existing = es.search(
                s -> s.index(INDEX_META)
                        .size(MAX_META_IDS)
                        .source(src -> src.fetch(false))
                        .query(q -> q.matchAll(m -> m)),
                Void.class);
        for (Hit<Void> h : existing.hits().hits()) {
            if (h.id() == null) {
                continue;
            }
            try {
                long esId = Long.parseLong(h.id());
                if (!dbIds.contains(esId)) {
                    deleteVideo(esId);
                }
            } catch (NumberFormatException ignored) {
                deleteQuietly(INDEX_META, h.id());
            }
        }
        return n;
    }

    public int syncSubtitles(int normVersion) throws IOException {
        ensureIndices();
        long esCount = es.count(c -> c.index(INDEX_SUBTITLE)).count();
        boolean forceAll = esCount == 0;
        List<Long> ids = videoRepo.findSubtitleIdsToSync(forceAll, normVersion);
        int rebuilt = 0;
        for (Long id : ids) {
            indexSubtitles(id, normVersion);
            rebuilt++;
        }
        return rebuilt;
    }

    private static Query buildSubtitleTermQuery(String term) {
        int[] r = term.codePoints().toArray();
        if (r.length == 0) {
            return null;
        }
        if (r.length == 1) {
            return Query.of(q -> q.term(tq -> tq.field("norm_seq.g1").value(term).boost(1.0f)));
        }
        if (r.length == 2) {
            return Query.of(q -> q.term(tq -> tq.field("norm_seq.g2").value(term).boost(2.0f)));
        }

        Set<String> g3Set = new LinkedHashSet<>();
        for (int i = 0; i + 3 <= r.length; i++) {
            g3Set.add(new String(r, i, 3));
        }
        float g3Boost = (float) (2.5 / g3Set.size());
        List<Query> g3Qs = new ArrayList<>(g3Set.size());
        for (String g : g3Set) {
            g3Qs.add(Query.of(q -> q.term(tq -> tq.field("norm_seq.g3").value(g).boost(g3Boost))));
        }
        Query fullQ = g3Qs.size() == 1 ? g3Qs.get(0) : Query.of(q -> q.bool(b -> b.must(g3Qs)));

        Set<String> g2Set = new LinkedHashSet<>();
        for (int i = 0; i + 2 <= r.length; i++) {
            g2Set.add(new String(r, i, 2));
        }
        float g2Boost = (float) (1.0 / g2Set.size());
        List<Query> g2Qs = new ArrayList<>(g2Set.size());
        for (String g : g2Set) {
            g2Qs.add(Query.of(q -> q.term(tq -> tq.field("norm_seq.g2").value(g).boost(g2Boost))));
        }
        Query fallbackQ = Query.of(q -> q.bool(b -> b.should(g2Qs).minimumShouldMatch("1")));
        return Query.of(q -> q.bool(b -> b.should(fullQ).should(fallbackQ).minimumShouldMatch("1")));
    }

    private static void addFilterClauses(BoolQuery.Builder root, Filters f, boolean includeTrack) {
        if (f == null) {
            return;
        }
        if (includeTrack && !f.safeTrack().isEmpty()) {
            root.filter(fl -> fl.term(tq -> tq.field("track").value(f.safeTrack())));
        }
        if (!f.safePlatform().isEmpty()) {
            root.filter(fl -> fl.term(tq -> tq.field("platform").value(f.safePlatform())));
        }
        if (f.creatorId() != null) {
            long cid = f.creatorId();
            root.filter(fl -> fl.term(tq -> tq.field("creator_id").value(cid)));
        }
        if (f.fromUnix() != null || f.toUnix() != null) {
            root.filter(fl -> fl.range(rq -> rq.longNumber(nr -> {
                nr.field("pub_ts");
                if (f.fromUnix() != null) {
                    nr.gte(f.fromUnix());
                }
                if (f.toUnix() != null) {
                    nr.lte(f.toUnix());
                }
                return nr;
            })));
        }
    }

    private static void addNormalized(Set<String> seen, String raw) {
        if (raw == null || raw.isBlank()) {
            return;
        }
        String norm = SubtitleNorm.normalize(raw.trim());
        if (!norm.isEmpty()) {
            seen.add(norm);
        }
    }

    private List<String> parseTags(Object raw) {
        if (raw == null) {
            return List.of();
        }
        try {
            return mapper.readValue(raw.toString(), new TypeReference<>() {});
        } catch (Exception e) {
            return List.of();
        }
    }

    private static boolean isAlreadyExists(ElasticsearchException e) {
        String msg = e.getMessage();
        return msg != null && msg.contains("resource_already_exists_exception");
    }
}
