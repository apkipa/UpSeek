package com.upseek.search;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UrlRules;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.CreatorRepository.CreatorRow;
import com.upseek.dal.repo.CreatorRepository.CreatorWithCountRow;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.AllVideoRow;
import com.upseek.dal.repo.VideoRepository.MetaScoringRow;
import com.upseek.dal.repo.VideoRepository.SearchFilterCriteria;
import com.upseek.dal.repo.VideoRepository.SearchVideoRow;
import com.upseek.search.SearchModels.AllCounts;
import com.upseek.search.SearchModels.AllItem;
import com.upseek.search.SearchModels.AllRequest;
import com.upseek.search.SearchModels.AllResult;
import com.upseek.search.SearchModels.AllVideoItem;
import com.upseek.search.SearchModels.CreatorItem;
import com.upseek.search.SearchModels.Filters;
import com.upseek.search.SearchModels.HitView;
import com.upseek.search.SearchModels.MetaCandidate;
import com.upseek.search.SearchModels.SubtitleDoc;
import com.upseek.search.SearchModels.SubtitleRequest;
import com.upseek.search.SearchModels.SubtitleResult;
import com.upseek.search.SearchModels.SubtitleSegment;
import com.upseek.search.SearchModels.VideoResult;
import com.upseek.search.SubtitleReranker.CreatorScore;
import com.upseek.search.SubtitleReranker.Fragment;
import com.upseek.search.SubtitleReranker.IdfFunc;
import com.upseek.search.SubtitleReranker.ScoredHit;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import com.upseek.system.config.ConfigController;
import com.upseek.system.config.SysConfigService;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Comparator;
import java.util.HashMap;
import java.util.HashSet;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.stream.Collectors;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;

/**
 * Full-text subtitle search, heterogeneous {@code /search/all} fusion, creator ranking,
 * and metadata candidate scoring matching Go's {@code internal/search/service.go} & {@code all.go}.
 */
@Service
public class SearchService {

    private static final Logger log = LoggerFactory.getLogger(SearchService.class);
    private static final Duration SEARCH_CACHE_TTL = Duration.ofMinutes(5);
    private static final Duration SUB_CACHE_TTL = Duration.ofHours(24);
    private static final int MAX_ALL_VIDEO_HITS = 3;
    private static final HexFormat HEX = HexFormat.of();

    record SubtitleGroup(long videoItemId, double score, List<HitView> hits) {}

    record CachedAllEntry(String k, long id, double s, boolean mm, int hc, List<HitView> h) {}

    record CachedAllPayload(List<CachedAllEntry> entries, AllCounts counts) {}

    record RankedCreator(CreatorItem item, double raw, double score) {}

    record VideoRow(
            long id,
            long creatorId,
            String title,
            String partTitle,
            String ingestMode,
            String coverKey,
            String creatorName,
            String platform,
            int durationSec,
            String pubTime,
            String sourceUrl,
            String ccStatus,
            String ccKey,
            String asrStatus,
            String asrKey,
            String spriteKey,
            String mediaStatus) {}

    record ReadyTrack(long videoId, String track, String subKey) {}

    record PendingHit(long videoId, String track, String subKey, ScoredHit hit) {}

    private final EsIndexService esIndex;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final S3StorageService storage;
    private final StringRedisTemplate cacheRedis;
    private final SysConfigService sysConfig;
    private final AiProviderService aiProviders;
    private final ObjectMapper mapper;

    public SearchService(
            EsIndexService esIndex,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            S3StorageService storage,
            @Qualifier("cacheRedisTemplate") StringRedisTemplate cacheRedis,
            SysConfigService sysConfig,
            AiProviderService aiProviders,
            ObjectMapper mapper) {
        this.esIndex = esIndex;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.storage = storage;
        this.cacheRedis = cacheRedis;
        this.sysConfig = sysConfig;
        this.aiProviders = aiProviders;
        this.mapper = mapper;
    }

    public SubtitleResult querySubtitles(SubtitleRequest req) {
        int page = Math.max(1, req.page());
        List<String> terms = SubtitleNorm.splitTerms(req.query());
        if (terms.isEmpty()) {
            return new SubtitleResult(List.of(), 0, page, SearchModels.VIDEOS_PER_PAGE);
        }
        Filters filters = req.safeFilters();
        List<SubtitleGroup> groups = cachedSubtitleGroups(terms, filters);
        int[] bounds = SearchModels.pageBounds(groups.size(), page);
        List<VideoResult> items = attachSubtitleMeta(groups.subList(bounds[0], bounds[1]));
        return new SubtitleResult(items, groups.size(), page, SearchModels.VIDEOS_PER_PAGE);
    }

    public AllResult queryAll(AllRequest req) {
        int page = Math.max(1, req.page());
        String rawQuery = req.query() == null ? "" : req.query().trim();
        List<String> terms = SubtitleNorm.splitTerms(rawQuery);
        List<String> metaTerms = SubtitleNorm.splitMetaTerms(rawQuery);
        if (terms.isEmpty() && metaTerms.isEmpty()) {
            return new AllResult(List.of(), 0, new AllCounts(0, 0, 0), page, SearchModels.VIDEOS_PER_PAGE);
        }
        Filters filters = req.safeFilters().withoutTrack();
        CachedAllPayload payload = cachedAllPayload(rawQuery, terms, metaTerms, filters);
        int[] bounds = SearchModels.pageBounds(payload.entries().size(), page);
        List<AllItem> items = hydrateAllEntries(payload.entries().subList(bounds[0], bounds[1]));
        return new AllResult(items, payload.entries().size(), payload.counts(), page, SearchModels.VIDEOS_PER_PAGE);
    }

    public record CreatorSearchPage(List<CreatorItem> items, int total) {}

    public CreatorSearchPage searchCreators(String rawQuery, String platform, int page, int size) {
        int safeSize = (size < 1 || size > 100) ? 20 : size;
        List<String> terms = SubtitleNorm.splitTerms(rawQuery);
        if (terms.isEmpty()) {
            return new CreatorSearchPage(List.of(), 0);
        }
        IdfFunc idf = esIndex.buildIdfFunc(terms);
        List<RankedCreator> ranked = rankCreators(terms, platform, idf);
        int total = ranked.size();
        int maxPage = total > 0 ? (total + safeSize - 1) / safeSize : 1;
        int safePage = Math.min(Math.max(page, 1), maxPage);
        int offset = (safePage - 1) * safeSize;
        if (offset >= total) {
            return new CreatorSearchPage(List.of(), total);
        }
        int end = Math.min(offset + safeSize, total);
        List<CreatorItem> items = ranked.subList(offset, end).stream().map(RankedCreator::item).toList();
        return new CreatorSearchPage(items, total);
    }

    public List<Long> rankMetaCandidates(String rawQuery, List<MetaCandidate> candidates) {
        if (candidates == null || candidates.isEmpty()) {
            return List.of();
        }
        String trimmed = rawQuery == null ? "" : rawQuery.trim();
        List<String> terms = SubtitleNorm.splitTerms(trimmed);
        List<String> metaTerms = SubtitleNorm.splitMetaTerms(trimmed);
        boolean hasExtra = !metaTerms.isEmpty() && !terms.equals(metaTerms);
        Set<String> qTokens = extractQueryIdTokens(trimmed);
        List<String> allTerms = new ArrayList<>(terms);
        allTerms.addAll(metaTerms);
        IdfFunc idf = esIndex.buildIdfFunc(allTerms);

        record Scored(long id, double score) {}
        List<Scored> scored = new ArrayList<>(candidates.size());
        for (MetaCandidate c : candidates) {
            MetaScores ms = scoreMetaChannels(c, terms, metaTerms, hasExtra, qTokens, idf);
            double s = SubtitleReranker.fuseVideoScore(ms.exactId(), ms.sTitle(), ms.sTags(), 0.0, 0);
            scored.add(new Scored(c.id(), s));
        }
        scored.sort((a, b) -> {
            if (Math.abs(a.score() - b.score()) > 1e-9) {
                return Double.compare(b.score(), a.score());
            }
            return Long.compare(b.id(), a.id());
        });
        return scored.stream().map(Scored::id).toList();
    }

    private int candidateDocs() {
        return sysConfig.getInt(
                "search.subtitle.candidates", "c", ConfigController.DEFAULT_SUBTITLE_CANDIDATES);
    }

    private int maxHits() {
        return sysConfig.getInt("search.subtitle.m", "m", ConfigController.DEFAULT_SUBTITLE_MAX_HITS);
    }

    private List<SubtitleGroup> cachedSubtitleGroups(List<String> terms, Filters f) {
        String key = subtitleCacheKey(terms, f);
        if (cacheRedis != null) {
            try {
                String raw = cacheRedis.opsForValue().get(key);
                if (raw != null) {
                    return mapper.readValue(raw, new TypeReference<>() {});
                }
            } catch (Exception ignored) {
                // cache miss
            }
        }
        List<SubtitleGroup> groups = computeSubtitles(terms, f);
        if (groups.size() > SearchModels.MAX_VIDEOS) {
            groups = groups.subList(0, SearchModels.MAX_VIDEOS);
        }
        if (cacheRedis != null) {
            try {
                cacheRedis.opsForValue().set(key, mapper.writeValueAsString(groups), SEARCH_CACHE_TTL);
            } catch (Exception ignored) {
                // ignore cache write failure
            }
        }
        return groups;
    }

    private List<SubtitleGroup> computeSubtitles(List<String> terms, Filters f) {
        List<String> docIds = esIndex.recallSubtitleTracks(terms, candidateDocs(), f);
        if (docIds.isEmpty()) {
            return List.of();
        }
        record DocRef(long videoId, String track) {}
        List<DocRef> refs = new ArrayList<>(docIds.size());
        Set<Long> vids = new LinkedHashSet<>();
        String trackFilter = f.safeTrack();
        for (String id : docIds) {
            int sep = id.indexOf(':');
            if (sep <= 0) {
                continue;
            }
            long vid;
            try {
                vid = Long.parseLong(id.substring(0, sep));
            } catch (NumberFormatException e) {
                continue;
            }
            String track = id.substring(sep + 1);
            if (!trackFilter.isEmpty() && !trackFilter.equals(track)) {
                continue;
            }
            if (f.videoItemId() != null && vid != f.videoItemId()) {
                continue;
            }
            refs.add(new DocRef(vid, track));
            vids.add(vid);
        }
        if (refs.isEmpty()) {
            return List.of();
        }

        Map<Long, VideoRow> videos = loadVideoRows(vids, f);
        List<ReadyTrack> ready = new ArrayList<>(refs.size());
        for (DocRef ref : refs) {
            VideoRow v = videos.get(ref.videoId());
            if (v == null) {
                continue;
            }
            String status = "asr".equals(ref.track()) ? v.asrStatus() : v.ccStatus();
            String subKey = "asr".equals(ref.track()) ? v.asrKey() : v.ccKey();
            if (!"READY".equals(status) || subKey == null || subKey.isEmpty()) {
                continue;
            }
            ready.add(new ReadyTrack(ref.videoId(), ref.track(), subKey));
        }
        if (ready.isEmpty()) {
            return List.of();
        }

        IdfFunc idf = esIndex.buildIdfFunc(terms);
        NormSeqLoad loaded = loadNormSeqs(ready);

        List<PendingHit> pending = new ArrayList<>();
        for (ReadyTrack rt : ready) {
            String normSeq = loaded.seqs().get(rt.subKey());
            if (normSeq == null || normSeq.isEmpty()) {
                continue;
            }
            List<Fragment> frags = SubtitleReranker.findFragments(terms, normSeq, idf);
            for (ScoredHit h : SubtitleReranker.scoreWindows(frags, terms, idf)) {
                pending.add(new PendingHit(rt.videoId(), rt.track(), rt.subKey(), h));
            }
        }
        if (pending.isEmpty()) {
            return List.of();
        }
        pending.sort(Comparator.comparingDouble((PendingHit p) -> p.hit().score()).reversed());
        int limit = maxHits();
        if (limit > 0 && pending.size() > limit) {
            pending = pending.subList(0, limit);
        }

        Map<String, SubtitleDoc> survivingDocs = loadSurvivingDocs(pending, loaded.preloadedDocs());
        Map<Long, List<HitView>> hitsByVideo = new LinkedHashMap<>();
        Map<Long, Double> scoreByVideo = new HashMap<>();

        for (PendingHit ph : pending) {
            SubtitleDoc doc = survivingDocs.get(ph.subKey());
            if (doc == null) {
                continue;
            }
            HitView view = SubtitleReranker.toView(doc, ph.hit());
            if (view == null) {
                continue;
            }
            view = view.withTrack(ph.track());
            hitsByVideo.computeIfAbsent(ph.videoId(), k -> new ArrayList<>()).add(view);
            scoreByVideo.merge(ph.videoId(), view.score(), Math::max);
        }

        List<SubtitleGroup> groups = new ArrayList<>(hitsByVideo.size());
        for (Map.Entry<Long, List<HitView>> e : hitsByVideo.entrySet()) {
            List<HitView> list = e.getValue();
            list.sort(Comparator.comparingDouble(HitView::score).reversed());
            groups.add(new SubtitleGroup(e.getKey(), scoreByVideo.get(e.getKey()), list));
        }
        groups.sort((a, b) -> {
            int cmp = Double.compare(b.score(), a.score());
            return cmp != 0 ? cmp : Long.compare(b.videoItemId(), a.videoItemId());
        });
        return groups;
    }

    private CachedAllPayload cachedAllPayload(
            String rawQuery, List<String> terms, List<String> metaTerms, Filters f) {
        String key = allCacheKey(rawQuery, f);
        if (cacheRedis != null) {
            try {
                String raw = cacheRedis.opsForValue().get(key);
                if (raw != null) {
                    return mapper.readValue(raw, CachedAllPayload.class);
                }
            } catch (Exception ignored) {
                // miss
            }
        }
        CachedAllPayload payload = computeAll(rawQuery, terms, metaTerms, f);
        if (cacheRedis != null) {
            try {
                cacheRedis.opsForValue().set(key, mapper.writeValueAsString(payload), SEARCH_CACHE_TTL);
            } catch (Exception ignored) {
                // ignore
            }
        }
        return payload;
    }

    private CachedAllPayload computeAll(
            String rawQuery, List<String> terms, List<String> metaTerms, Filters f) {
        List<String> allIdfTerms = new ArrayList<>(terms);
        allIdfTerms.addAll(metaTerms);
        IdfFunc idf = esIndex.buildIdfFunc(allIdfTerms);

        int creatorsCount = 0;
        int videosCount = 0;
        List<CachedAllEntry> entries = new ArrayList<>();

        if (f.creatorId() == null && f.videoItemId() == null) {
            List<RankedCreator> creators = rankCreators(terms, f.safePlatform(), idf);
            creatorsCount = creators.size();
            for (RankedCreator rc : creators) {
                entries.add(new CachedAllEntry(
                        SearchModels.KIND_CREATOR, rc.item().id(), rc.score(), false, 0, null));
            }
        }

        List<SubtitleGroup> subGroups = terms.isEmpty() ? List.of() : cachedSubtitleGroups(terms, f);
        int subtitlesCount = subGroups.size();

        List<Long> metaIds = metaTerms.isEmpty() ? List.of() : esIndex.recallMetaFiltered(metaTerms, f);
        if (f.videoItemId() != null && !metaIds.isEmpty()) {
            long target = f.videoItemId();
            metaIds = metaIds.stream().filter(id -> id == target).toList();
        }

        Set<Long> metaSet = new HashSet<>(metaIds);
        Set<Long> candIds = new LinkedHashSet<>(metaIds);
        Map<Long, SubtitleGroup> subByVideo = new HashMap<>(subGroups.size());
        for (SubtitleGroup g : subGroups) {
            subByVideo.put(g.videoItemId(), g);
            candIds.add(g.videoItemId());
        }

        if (!candIds.isEmpty()) {
            Map<Long, MetaCandidate> rows = loadMetaScoringRows(candIds, f);
            for (Long id : metaSet) {
                if (rows.containsKey(id)) {
                    videosCount++;
                }
            }
            boolean hasExtra = !metaTerms.isEmpty() && !terms.equals(metaTerms);
            Set<String> qTokens = extractQueryIdTokens(rawQuery);
            for (Long id : candIds) {
                MetaCandidate row = rows.get(id);
                if (row == null) {
                    continue;
                }
                MetaScores ms = scoreMetaChannels(row, terms, metaTerms, hasExtra, qTokens, idf);
                double sSub = 0.0;
                int hitCount = 0;
                List<HitView> topHits = null;
                SubtitleGroup sg = subByVideo.get(id);
                if (sg != null) {
                    sSub = sg.score();
                    hitCount = sg.hits().size();
                    topHits = new ArrayList<>(sg.hits().subList(0, Math.min(hitCount, MAX_ALL_VIDEO_HITS)));
                }
                double score = SubtitleReranker.fuseVideoScore(ms.exactId(), ms.sTitle(), ms.sTags(), sSub, hitCount);
                if (score <= 0.0) {
                    continue;
                }
                entries.add(new CachedAllEntry(
                        SearchModels.KIND_VIDEO, id, score, metaSet.contains(id), hitCount, topHits));
            }
        }

        entries.sort((a, b) -> {
            if (Math.abs(a.s() - b.s()) > 1e-9) {
                return Double.compare(b.s(), a.s());
            }
            if (!a.k().equals(b.k())) {
                return SearchModels.KIND_CREATOR.equals(a.k()) ? -1 : 1;
            }
            return Long.compare(b.id(), a.id());
        });
        if (entries.size() > SearchModels.MAX_VIDEOS) {
            entries = entries.subList(0, SearchModels.MAX_VIDEOS);
        }
        return new CachedAllPayload(entries, new AllCounts(videosCount, subtitlesCount, creatorsCount));
    }

    private List<RankedCreator> rankCreators(List<String> terms, String platform, IdfFunc idf) {
        if (terms == null || terms.isEmpty()) {
            return List.of();
        }
        String p = platform == null ? "" : platform.trim();
        Instant now = Instant.now();
        List<CreatorRow> rows = creatorRepo.listCreatorsForSearch(p);

        List<RankedCreator> matched = new ArrayList<>();
        for (CreatorRow r : rows) {
            CreatorScore cs = SubtitleReranker.scoreCreatorMatch(terms, r.name(), r.platformUid(), idf);
            if (cs.score() <= 0.0) {
                continue;
            }
            CreatorItem item = new CreatorItem(
                    r.id(), r.platform(), r.platformUid(), r.name(), presignGet(r.avatarKey(), now), r.spaceUrl(), 0);
            matched.add(new RankedCreator(item, cs.raw(), cs.score()));
        }
        if (matched.isEmpty()) {
            return List.of();
        }

        List<Long> cids = matched.stream().map(rc -> rc.item().id()).toList();
        Map<Long, Integer> counts = videoRepo.countByCreatorIds(cids);

        List<RankedCreator> withCounts = matched.stream()
                .map(rc -> new RankedCreator(
                        rc.item().withVideoCount(counts.getOrDefault(rc.item().id(), 0)),
                        rc.raw(),
                        rc.score()))
                .collect(Collectors.toCollection(ArrayList::new));

        withCounts.sort((a, b) -> {
            if (Math.abs(a.raw() - b.raw()) > 1e-9) {
                return Double.compare(b.raw(), a.raw());
            }
            if (a.item().videoCount() != b.item().videoCount()) {
                return Integer.compare(b.item().videoCount(), a.item().videoCount());
            }
            return Long.compare(b.item().id(), a.item().id());
        });
        return withCounts;
    }

    private record MetaScores(boolean exactId, double sTitle, double sTags) {}

    private MetaScores scoreMetaChannels(
            MetaCandidate row,
            List<String> terms,
            List<String> metaTerms,
            boolean hasExtraMetaTerms,
            Set<String> qTokens,
            IdfFunc idf) {
        boolean exactId = matchVideoId(row.sourceUrl(), qTokens);
        String normTitle = SubtitleNorm.normalize(row.title());
        String normPart = SubtitleNorm.normalize(row.partTitle());
        double sTitle = Math.max(
                SubtitleReranker.scoreField(terms, normTitle, idf),
                SubtitleReranker.scoreField(terms, normPart, idf));
        if (hasExtraMetaTerms) {
            sTitle = Math.max(
                    sTitle,
                    Math.max(
                            SubtitleReranker.scoreField(metaTerms, normTitle, idf),
                            SubtitleReranker.scoreField(metaTerms, normPart, idf)));
        }

        List<String> normTags = new ArrayList<>();
        if (row.tags() != null) {
            for (String tg : row.tags()) {
                String nt = SubtitleNorm.normalize(tg);
                if (!nt.isEmpty()) {
                    normTags.add(nt);
                }
            }
        }
        if (row.sourceUrl() != null && !row.sourceUrl().isEmpty() && UrlRules.searchTokens(row.sourceUrl()).isEmpty()) {
            String nt = SubtitleNorm.normalize(row.sourceUrl());
            if (!nt.isEmpty()) {
                normTags.add(nt);
            }
        }
        double sTags = 0.0;
        if (!normTags.isEmpty()) {
            String joined = String.join("\0", normTags);
            sTags = SubtitleReranker.scoreField(terms, joined, idf);
            if (hasExtraMetaTerms) {
                sTags = Math.max(sTags, SubtitleReranker.scoreField(metaTerms, joined, idf));
            }
        }
        return new MetaScores(exactId, sTitle, sTags);
    }

    private static Set<String> extractQueryIdTokens(String rawQuery) {
        Set<String> tokens = new HashSet<>();
        if (rawQuery == null || rawQuery.isBlank()) {
            return tokens;
        }
        for (String field : rawQuery.trim().split("\\s+")) {
            if (UrlRules.isHttpUrl(field)) {
                List<String> extTokens = UrlRules.searchTokens(field);
                if (!extTokens.isEmpty()) {
                    String nt = SubtitleNorm.normalize(extTokens.get(0));
                    if (!nt.isEmpty()) {
                        tokens.add(nt);
                    }
                    continue;
                }
            }
            String nt = SubtitleNorm.normalize(field);
            if (!nt.isEmpty()) {
                tokens.add(nt);
            }
        }
        return tokens;
    }

    private static boolean matchVideoId(String sourceUrl, Set<String> qTokens) {
        if (sourceUrl == null || sourceUrl.isEmpty() || qTokens.isEmpty()) {
            return false;
        }
        List<String> extTokens = UrlRules.searchTokens(sourceUrl);
        if (!extTokens.isEmpty()) {
            for (String tok : extTokens) {
                String nt = SubtitleNorm.normalize(tok);
                if (!nt.isEmpty() && qTokens.contains(nt)) {
                    return true;
                }
            }
            return false;
        }
        String normSrc = SubtitleNorm.normalize(sourceUrl);
        return !normSrc.isEmpty() && qTokens.contains(normSrc);
    }

    private List<VideoResult> attachSubtitleMeta(List<SubtitleGroup> groups) {
        if (groups.isEmpty()) {
            return List.of();
        }
        List<Long> ids = groups.stream().map(SubtitleGroup::videoItemId).toList();
        Map<Long, VideoRow> rows = loadVideoRows(ids, null);
        Instant now = Instant.now();
        List<VideoResult> out = new ArrayList<>(groups.size());
        for (SubtitleGroup g : groups) {
            VideoRow v = rows.get(g.videoItemId());
            if (v == null) {
                continue;
            }
            List<HitView> hits = g.hits().stream()
                    .map(h -> h.withJumpUrl(UrlRules.renderJumpUrl(v.platform(), v.sourceUrl(), (int) h.startSec())))
                    .toList();
            out.add(new VideoResult(
                    g.videoItemId(),
                    v.creatorId(),
                    v.title(),
                    v.partTitle(),
                    v.ingestMode(),
                    v.creatorName(),
                    v.platform(),
                    presignGet(v.coverKey(), now),
                    v.durationSec(),
                    v.pubTime(),
                    v.sourceUrl(),
                    v.mediaStatus(),
                    g.score(),
                    hits));
        }
        return out;
    }

    private List<AllItem> hydrateAllEntries(List<CachedAllEntry> entries) {
        if (entries.isEmpty()) {
            return List.of();
        }
        List<Long> creatorIds = new ArrayList<>();
        List<Long> videoIds = new ArrayList<>();
        for (CachedAllEntry e : entries) {
            if (SearchModels.KIND_CREATOR.equals(e.k())) {
                creatorIds.add(e.id());
            } else if (SearchModels.KIND_VIDEO.equals(e.k())) {
                videoIds.add(e.id());
            }
        }
        Instant now = Instant.now();

        Map<Long, CreatorItem> creatorMap = new HashMap<>();
        if (!creatorIds.isEmpty()) {
            for (CreatorWithCountRow r : creatorRepo.findWithVideoCountByIds(creatorIds)) {
                creatorMap.put(
                        r.id(),
                        new CreatorItem(
                                r.id(),
                                r.platform(),
                                r.platformUid(),
                                r.name(),
                                presignGet(r.avatarKey(), now),
                                r.spaceUrl(),
                                r.videoCount()));
            }
        }

        Map<Long, AllVideoItem> videoMap = new HashMap<>();
        if (!videoIds.isEmpty()) {
            Optional<ResolvedModel> activeVisual = aiProviders.resolveVisualOptional(null);
            String activeSpace = activeVisual.map(ResolvedModel::space).orElse("");
            boolean activeOk = activeVisual.isPresent();

            for (AllVideoRow r : videoRepo.findHydratedAllVideos(videoIds)) {
                String visualState = aiProviders.resolveVisualState(
                        r.visualStatus(), r.visualModel(), activeSpace, activeOk);
                videoMap.put(
                        r.id(),
                        new AllVideoItem(
                                r.id(),
                                r.creatorId(),
                                r.creatorName(),
                                r.platform(),
                                r.ingestMode(),
                                r.title(),
                                r.partTitle(),
                                presignGet(r.coverKey(), now),
                                r.durationSec(),
                                r.pubTime(),
                                r.sourceUrl(),
                                r.mediaStatus(),
                                r.ccStatus(),
                                r.asrStatus(),
                                r.visualStatus(),
                                visualState,
                                r.summaryStatus(),
                                r.normVersion(),
                                r.taskStatus(),
                                false,
                                0,
                                null));
            }
        }

        List<AllItem> out = new ArrayList<>(entries.size());
        for (CachedAllEntry e : entries) {
            if (SearchModels.KIND_CREATOR.equals(e.k())) {
                CreatorItem c = creatorMap.get(e.id());
                if (c != null) {
                    out.add(new AllItem(SearchModels.KIND_CREATOR, e.s(), c, null));
                }
            } else if (SearchModels.KIND_VIDEO.equals(e.k())) {
                AllVideoItem v = videoMap.get(e.id());
                if (v == null) {
                    continue;
                }
                List<HitView> hits = null;
                if (e.h() != null && !e.h().isEmpty()) {
                    hits = e.h().stream()
                            .map(h -> h.withJumpUrl(
                                    UrlRules.renderJumpUrl(v.platform(), v.sourceUrl(), (int) h.startSec())))
                            .toList();
                }
                AllVideoItem hydrated = new AllVideoItem(
                        v.videoItemId(),
                        v.creatorId(),
                        v.creatorName(),
                        v.platform(),
                        v.ingestMode(),
                        v.title(),
                        v.partTitle(),
                        v.coverUrl(),
                        v.durationSec(),
                        v.pubTime(),
                        v.sourceUrl(),
                        v.mediaStatus(),
                        v.ccStatus(),
                        v.asrStatus(),
                        v.visualStatus(),
                        v.visualState(),
                        v.summaryStatus(),
                        v.normVersion(),
                        v.taskStatus(),
                        e.mm(),
                        e.hc(),
                        hits);
                out.add(new AllItem(SearchModels.KIND_VIDEO, e.s(), null, hydrated));
            }
        }
        return out;
    }

    Map<Long, VideoRow> loadVideoRows(Collection<Long> ids, Filters f) {
        Map<Long, VideoRow> out = new HashMap<>();
        if (ids == null || ids.isEmpty()) {
            return out;
        }
        SearchFilterCriteria criteria = toSearchCriteria(f);
        Map<Long, SearchVideoRow> rows = videoRepo.findSearchVideoRows(ids, criteria);
        for (SearchVideoRow r : rows.values()) {
            out.put(
                    r.id(),
                    new VideoRow(
                            r.id(),
                            r.creatorId(),
                            r.title(),
                            r.partTitle(),
                            r.ingestMode(),
                            r.coverKey(),
                            r.creatorName(),
                            r.platform(),
                            r.durationSec(),
                            r.pubTime(),
                            r.sourceUrl(),
                            r.ccStatus(),
                            r.ccKey(),
                            r.asrStatus(),
                            r.asrKey(),
                            r.spriteKey(),
                            r.mediaStatus()));
        }
        return out;
    }

    private Map<Long, MetaCandidate> loadMetaScoringRows(Collection<Long> ids, Filters f) {
        Map<Long, MetaCandidate> out = new HashMap<>();
        if (ids.isEmpty()) {
            return out;
        }
        Map<Long, MetaScoringRow> rows = videoRepo.findMetaScoringRows(ids, toSearchCriteria(f));
        for (MetaScoringRow r : rows.values()) {
            List<String> tags = List.of();
            String tagsJson = r.tagsJson();
            if (tagsJson != null && !tagsJson.isBlank()) {
                try {
                    tags = mapper.readValue(tagsJson, new TypeReference<>() {});
                } catch (Exception ignored) {
                    // keep empty
                }
            }
            out.put(r.id(), new MetaCandidate(r.id(), r.title(), r.partTitle(), tags, r.sourceUrl()));
        }
        return out;
    }

    private static SearchFilterCriteria toSearchCriteria(Filters f) {
        if (f == null) {
            return null;
        }
        return new SearchFilterCriteria(f.creatorId(), f.safePlatform(), f.fromUnix(), f.toUnix());
    }

    private record NormSeqLoad(Map<String, String> seqs, Map<String, SubtitleDoc> preloadedDocs) {}

    private NormSeqLoad loadNormSeqs(List<ReadyTrack> ready) {
        List<ReadyTrack> unique = new ArrayList<>(ready.size());
        Set<String> seen = new HashSet<>();
        for (ReadyTrack rt : ready) {
            if (seen.add(rt.subKey())) {
                unique.add(rt);
            }
        }
        Map<String, String> seqs = new HashMap<>(unique.size());
        Map<String, SubtitleDoc> preloaded = new HashMap<>();
        List<ReadyTrack> cold = new ArrayList<>();

        if (cacheRedis != null && !unique.isEmpty()) {
            List<String> keys = unique.stream().map(rt -> subseqCacheKey(rt.subKey())).toList();
            try {
                List<String> vals = cacheRedis.opsForValue().multiGet(keys);
                if (vals != null && vals.size() == unique.size()) {
                    for (int i = 0; i < unique.size(); i++) {
                        String v = vals.get(i);
                        if (v == null || v.isEmpty()) {
                            cold.add(unique.get(i));
                        } else {
                            seqs.put(unique.get(i).subKey(), v);
                        }
                    }
                } else {
                    cold.addAll(unique);
                }
            } catch (Exception e) {
                cold.addAll(unique);
            }
        } else {
            cold.addAll(unique);
        }

        for (ReadyTrack rt : cold) {
            SubtitleDoc doc = loadDoc(rt.videoId(), rt.track(), rt.subKey());
            if (doc != null) {
                seqs.put(rt.subKey(), doc.normSeq());
                preloaded.put(rt.subKey(), doc);
            }
        }
        return new NormSeqLoad(seqs, preloaded);
    }

    private Map<String, SubtitleDoc> loadSurvivingDocs(
            List<PendingHit> pending, Map<String, SubtitleDoc> preloaded) {
        Map<String, SubtitleDoc> out = new HashMap<>(preloaded);
        List<ReadyTrack> misses = new ArrayList<>();
        Set<String> seen = new HashSet<>();
        for (PendingHit ph : pending) {
            if (!out.containsKey(ph.subKey()) && seen.add(ph.subKey())) {
                misses.add(new ReadyTrack(ph.videoId(), ph.track(), ph.subKey()));
            }
        }
        if (misses.isEmpty()) {
            return out;
        }
        List<ReadyTrack> cold = new ArrayList<>();
        if (cacheRedis != null) {
            List<String> keys = misses.stream().map(rt -> subdocCacheKey(rt.subKey())).toList();
            try {
                List<String> vals = cacheRedis.opsForValue().multiGet(keys);
                if (vals != null && vals.size() == misses.size()) {
                    for (int i = 0; i < misses.size(); i++) {
                        String raw = vals.get(i);
                        if (raw == null || raw.isEmpty()) {
                            cold.add(misses.get(i));
                            continue;
                        }
                        try {
                            out.put(misses.get(i).subKey(), mapper.readValue(raw, SubtitleDoc.class));
                        } catch (Exception e) {
                            cold.add(misses.get(i));
                        }
                    }
                } else {
                    cold.addAll(misses);
                }
            } catch (Exception e) {
                cold.addAll(misses);
            }
        } else {
            cold.addAll(misses);
        }
        for (ReadyTrack rt : cold) {
            SubtitleDoc doc = loadDoc(rt.videoId(), rt.track(), rt.subKey());
            if (doc != null) {
                out.put(rt.subKey(), doc);
            }
        }
        return out;
    }

    private SubtitleDoc loadDoc(long videoId, String track, String subKey) {
        String docKey = subdocCacheKey(subKey);
        String seqKey = subseqCacheKey(subKey);
        if (cacheRedis != null) {
            try {
                String raw = cacheRedis.opsForValue().get(docKey);
                if (raw != null && !raw.isEmpty()) {
                    SubtitleDoc d = mapper.readValue(raw, SubtitleDoc.class);
                    cacheRedis.opsForValue().set(seqKey, d.normSeq(), SUB_CACHE_TTL);
                    return d;
                }
            } catch (Exception ignored) {
                // fall through to S3
            }
        }
        try {
            byte[] raw = storage.getBytes(subKey);
            List<SubtitleSegment> segs = mapper.readValue(raw, new TypeReference<>() {});
            SubtitleDoc built = SubtitleNorm.buildDoc(videoId, track, segs);
            SubtitleDoc d = new SubtitleDoc(
                    built.videoItemId(), built.track(), subKey, built.normSeq(), built.anchors(), built.segments());
            if (cacheRedis != null) {
                try {
                    cacheRedis.opsForValue().set(seqKey, d.normSeq(), SUB_CACHE_TTL);
                    cacheRedis.opsForValue().set(docKey, mapper.writeValueAsString(d), SUB_CACHE_TTL);
                } catch (Exception ignored) {
                    // ignore cache write failure
                }
            }
            return d;
        } catch (Exception e) {
            log.warn("load subtitle doc failed video={} track={} key={} err={}", videoId, track, subKey, e.getMessage());
            return null;
        }
    }

    private static String subseqCacheKey(String subKey) {
        return "upseek:subseq:v" + SubtitleNorm.CURRENT_NORM_VERSION + ":" + subKey;
    }

    private static String subdocCacheKey(String subKey) {
        return "upseek:subdoc:v" + SubtitleNorm.CURRENT_NORM_VERSION + ":" + subKey;
    }

    private String subtitleCacheKey(List<String> terms, Filters f) {
        String qHex = sha256Hex(String.join(" ", terms));
        String fHex = sha256Hex(safeJson(f));
        return "upseek:search:subtitle:" + candidateDocs() + ":" + maxHits() + ":" + qHex + ":" + fHex;
    }

    private String allCacheKey(String rawQuery, Filters f) {
        String qHex = sha256Hex(rawQuery);
        String fHex = sha256Hex(safeJson(f));
        return "upseek:search:all:v4:" + candidateDocs() + ":" + maxHits() + ":" + qHex + ":" + fHex;
    }

    private String presignGet(String key, Instant now) {
        if (storage == null || key == null || key.isEmpty()) {
            return "";
        }
        return storage.presignGet(key);
    }

    private String safeJson(Object o) {
        try {
            return mapper.writeValueAsString(o);
        } catch (Exception e) {
            return "";
        }
    }

    private static String sha256Hex(String s) {
        try {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            return HEX.formatHex(md.digest(s.getBytes(StandardCharsets.UTF_8)));
        } catch (Exception e) {
            throw new IllegalStateException(e);
        }
    }
}
