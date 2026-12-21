package com.upseek.catalog.video;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.catalog.preview.ExtractorRpcClient;
import com.upseek.catalog.preview.ExtractorRpcClient.ExtractedMeta;
import com.upseek.catalog.preview.ExtractorRpcClient.MetaRpcResult;
import com.upseek.catalog.preview.PreviewController;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.UrlRules;
import com.upseek.core.UrlRules.ParsedIds;
import com.upseek.dal.entity.VideoItemEntity;
import com.upseek.dal.mapper.VideoItemMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.DeleteVideoRow;
import com.upseek.dal.repo.VideoRepository.MetaScoringRow;
import com.upseek.dal.repo.VideoRepository.RedoVideoRow;
import com.upseek.dal.repo.VideoRepository.SubtitleStatusRow;
import com.upseek.dal.repo.VideoRepository.SummaryMetaRow;
import com.upseek.dal.repo.VideoRepository.VideoCatalogRow;
import com.upseek.dal.repo.VideoRepository.VideoFilterCriteria;
import com.upseek.pipeline.orchestrator.OrchestratorService;
import com.upseek.pipeline.task.SseEventBus;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.pipeline.task.TaskDag;
import com.upseek.pipeline.task.TaskDag.CreatedGroup;
import com.upseek.pipeline.task.TaskDag.TaskNode;
import com.upseek.pipeline.task.TaskLiveStore;
import com.upseek.search.EsIndexService;
import com.upseek.search.SearchModels.Filters;
import com.upseek.search.SearchModels.MetaCandidate;
import com.upseek.search.SearchModels.VideoMetaIndexInfo;
import com.upseek.search.SearchService;
import com.upseek.search.SubtitleNorm;
import com.upseek.search.VisualSearchService;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.ObjectKeys;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import org.redisson.api.RLock;
import org.redisson.api.RedissonClient;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Video catalog CRUD, single & batch URL ingest, safe delete with {@link ObjGcService},
 * single-stage/full redo, and summary read/trigger matching Go's {@code video_handlers.go},
 * {@code url_ingest.go}, {@code delete_video.go}, {@code redo.go}, and {@code summary_handlers.go}.
 */
@Service
public class VideoService {

    private static final Map<String, List<String>> REDO_STATIC_SCOPES = Map.of(
            "visual", List.of(TaskConstants.TYPE_VISUAL),
            "asr", List.of(TaskConstants.TYPE_ASR),
            "sprite", List.of(TaskConstants.TYPE_SPRITE),
            "summary", List.of(TaskConstants.TYPE_SUMMARY));

    private static final Logger log = LoggerFactory.getLogger(VideoService.class);

    public record VideoView(
            long id,
            long creatorId,
            String creatorName,
            String platform,
            String creatorSpaceUrl,
            String ingestMode,
            String title,
            String partTitle,
            @JsonInclude(JsonInclude.Include.ALWAYS) String description,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) List<String> tags,
            int durationSec,
            @JsonInclude(JsonInclude.Include.ALWAYS) String pubTime,
            String coverUrl,
            String spriteUrl,
            boolean hasVideo,
            String sourceUrl,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String spriteStatus,
            String visualStatus,
            String summaryStatus,
            int normVersion,
            String visualModel,
            String visualState,
            String taskStatus,
            String createdAt,
            String updatedAt) {

        VideoView withTags(List<String> newTags) {
            return new VideoView(
                    id, creatorId, creatorName, platform, creatorSpaceUrl, ingestMode, title, partTitle,
                    description, newTags, durationSec, pubTime, coverUrl, spriteUrl, hasVideo, sourceUrl,
                    mediaStatus, ccStatus, asrStatus, spriteStatus, visualStatus, summaryStatus, normVersion,
                    visualModel, visualState, taskStatus, createdAt, updatedAt);
        }
    }

    public record CreateVideoUrlItem(String title, String sourceUrl) {}

    public record CreateVideoRequest(String mode, String title, String sourceUrl, List<CreateVideoUrlItem> items) {}

    public record CreatedUrlResult(
            long id, long groupId, Map<String, Long> tasks, String title, int durationSec) {}

    public record BatchUrlItemResult(
            int index,
            String sourceUrl,
            String status,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long id,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long groupId,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String title,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long existingVideoId,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String error,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String detail) {}

    public record SummaryChapter(
            double startSec,
            double endSec,
            String title,
            String summary,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String jumpUrl) {

        SummaryChapter withJumpUrl(String url) {
            return new SummaryChapter(startSec, endSec, title, summary, url);
        }
    }

    public record StoredSummaryDoc(
            String overallSummary,
            List<SummaryChapter> chapters,
            String srcAsrKey,
            String srcCcKey,
            String srcSpriteKey) {}

    /**
     * Public summary payload: deliberately omits internal S3 keys {@code src_asr_key} and {@code src_cc_key}.
     */
    public record SummaryView(String overallSummary, List<SummaryChapter> chapters) {}

    private final VideoItemMapper videoMapper;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final TaskRepository taskRepo;
    private final TransactionTemplate txTemplate;
    private final RedissonClient redisson;
    private final ExtractorRpcClient extractorRpc;
    private final EsIndexService esIndex;
    private final SearchService searchService;
    private final VisualSearchService visualSearch;
    private final TaskDag taskDag;
    private final OrchestratorService orchestrator;
    private final TaskLiveStore live;
    private final SseEventBus sseBus;
    private final S3StorageService storage;
    private final ObjGcService objGc;
    private final AiProviderService aiProviders;
    private final ObjectMapper mapper;

    public VideoService(
            VideoItemMapper videoMapper,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            TaskRepository taskRepo,
            TransactionTemplate txTemplate,
            RedissonClient redisson,
            ExtractorRpcClient extractorRpc,
            EsIndexService esIndex,
            SearchService searchService,
            VisualSearchService visualSearch,
            TaskDag taskDag,
            OrchestratorService orchestrator,
            TaskLiveStore live,
            SseEventBus sseBus,
            S3StorageService storage,
            ObjGcService objGc,
            AiProviderService aiProviders,
            ObjectMapper mapper) {
        this.videoMapper = videoMapper;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.taskRepo = taskRepo;
        this.txTemplate = txTemplate;
        this.redisson = redisson;
        this.extractorRpc = extractorRpc;
        this.esIndex = esIndex;
        this.searchService = searchService;
        this.visualSearch = visualSearch;
        this.taskDag = taskDag;
        this.orchestrator = orchestrator;
        this.live = live;
        this.sseBus = sseBus;
        this.storage = storage;
        this.objGc = objGc;
        this.aiProviders = aiProviders;
        this.mapper = mapper;
    }

    public Map<String, Object> listVideos(
            long creatorId,
            int page,
            int size,
            String rawQ,
            String rawPlatform,
            long fromUnix,
            long toUnix,
            String statusFilter,
            String sortParam) {
        int safePage = Math.max(1, page);
        int safeSize = (size < 1 || size > 100) ? 20 : size;
        long offset = (long) (safePage - 1) * safeSize;
        String q = rawQ == null ? "" : rawQ.trim();
        String platform = rawPlatform == null ? "" : rawPlatform.trim();
        String sort = sortParam == null ? "" : sortParam.trim();

        List<Long> recalledIds = null;
        if (!q.isEmpty()) {
            Filters mf = new Filters(
                    creatorId > 0 ? creatorId : null,
                    platform,
                    null,
                    "",
                    fromUnix > 0 ? fromUnix : null,
                    toUnix > 0 ? toUnix : null);
            List<Long> ids = esIndex.recallMetaFiltered(SubtitleNorm.splitMetaTerms(q), mf);
            if (ids.isEmpty()) {
                return Map.of("items", List.of(), "total", 0, "page", safePage, "size", safeSize);
            }
            recalledIds = ids;
        }
        VideoFilterCriteria criteria =
                new VideoFilterCriteria(creatorId, recalledIds, platform, fromUnix, toUnix, statusFilter);

        if (!q.isEmpty() && (sort.isEmpty() || "relevance".equals(sort))) {
            return listVideosByRelevance(q, criteria, safePage, safeSize, offset);
        }

        int total = videoRepo.countFiltered(criteria);
        List<VideoCatalogRow> rows = videoRepo.listFilteredPage(criteria, sort, safeSize, offset);

        Optional<ResolvedModel> active = aiProviders.resolveVisualOptional(null);
        String activeSpace = active.map(ResolvedModel::space).orElse("");
        boolean activeOk = active.isPresent();

        List<VideoView> items = rows.stream()
                .map(r -> mapVideoRow(r, activeSpace, activeOk))
                .toList();
        return Map.of("items", items, "total", total, "page", safePage, "size", safeSize);
    }

    private Map<String, Object> listVideosByRelevance(
            String q, VideoFilterCriteria criteria, int page, int size, long offset) {
        List<MetaScoringRow> rawCands = videoRepo.listFilteredMetaCandidates(criteria);
        List<MetaCandidate> cands = rawCands.stream()
                .map(r -> new MetaCandidate(
                        r.id(), r.title(), r.partTitle(), parseTags(r.tagsJson()), r.sourceUrl()))
                .toList();
        int total = cands.size();
        if (total == 0 || offset >= total) {
            return Map.of("items", List.of(), "total", total, "page", page, "size", size);
        }
        List<Long> ranked = searchService.rankMetaCandidates(q, cands);
        int end = (int) Math.min(offset + size, total);
        List<Long> pageIds = ranked.subList((int) offset, end);

        List<VideoCatalogRow> rows = videoRepo.findCatalogRowsByIds(pageIds);

        Optional<ResolvedModel> active = aiProviders.resolveVisualOptional(null);
        String activeSpace = active.map(ResolvedModel::space).orElse("");
        boolean activeOk = active.isPresent();

        Map<Long, VideoView> byId = new HashMap<>(rows.size());
        for (VideoCatalogRow r : rows) {
            VideoView v = mapVideoRow(r, activeSpace, activeOk);
            byId.put(v.id(), v);
        }
        List<VideoView> items = new ArrayList<>(pageIds.size());
        for (Long id : pageIds) {
            VideoView v = byId.get(id);
            if (v != null) {
                items.add(v);
            }
        }
        return Map.of("items", items, "total", total, "page", page, "size", size);
    }

    public VideoView getVideo(long id) {
        if (id <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        VideoCatalogRow row = videoRepo.findDetailById(id)
                .orElseThrow(() -> new ApiException(404, ErrorCodes.NOT_FOUND));
        Optional<ResolvedModel> active = aiProviders.resolveVisualOptional(null);
        VideoView v = mapVideoRow(row, active.map(ResolvedModel::space).orElse(""), active.isPresent());
        if (row.tagsJson() != null) {
            v = v.withTags(parseTags(row.tagsJson()));
        }
        return v;
    }

    public CreatedUrlResult ingestSingleUrl(long userId, String rawUrl, String rawTitle) {
        String sourceUrl = rawUrl == null ? "" : rawUrl.trim();
        if (sourceUrl.isEmpty()) {
            throw new ApiException(400, "source_url_required");
        }
        if (!UrlRules.isHttpUrl(sourceUrl)) {
            throw new ApiException(400, "invalid_url");
        }
        String detected = UrlRules.detectPlatform(sourceUrl);
        if (detected.isEmpty() || "other".equals(detected)) {
            throw new ApiException(400, "unsupported_platform");
        }

        MetaRpcResult rpc = extractorRpc.fetchMeta(sourceUrl);
        ExtractedMeta meta = rpc.meta();
        String platform = rpc.platform().isEmpty() ? detected : rpc.platform();
        String sourceKey = rpc.sourceKey();
        String canonicalUrl = rpc.canonicalUrl().isEmpty() ? sourceUrl : rpc.canonicalUrl();

        long creatorId = upsertCreator(platform, meta.ownerUid(), meta.ownerName(), meta.ownerSpaceUrl());
        String lockKey = "upseek:lock:ingest:" + creatorId + ":" + sourceKey;
        RLock lock = redisson.getLock(lockKey);
        boolean acquired;
        try {
            acquired = lock.tryLock(0, 30, TimeUnit.SECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new ApiException(500, ErrorCodes.DB_ERROR, e);
        }
        if (!acquired) {
            throw new ApiException(409, "ingest_in_progress");
        }

        String title = (rawTitle != null && !rawTitle.trim().isEmpty()) ? rawTitle.trim() : meta.title();
        List<String> normalizedTags = UrlRules.normalizeTags(meta.tags());
        String tagsJson = null;
        if (!normalizedTags.isEmpty()) {
            try {
                tagsJson = mapper.writeValueAsString(normalizedTags);
            } catch (Exception e) {
                throw new ApiException(500, ErrorCodes.DB_ERROR, e);
            }
        }
        final String finalTagsJson = tagsJson;
        final String desc = (meta.description() != null && !meta.description().isEmpty()) ? meta.description() : null;

        record InsertOutcome(long videoId, CreatedGroup group) {}
        InsertOutcome inserted;
        try {
            inserted = txTemplate.execute(tx -> {
                creatorRepo.lockById(creatorId);
                if (!sourceKey.isEmpty()) {
                    Optional<Long> dup = videoRepo.findDuplicateBySourceKey(sourceKey, creatorId);
                    if (dup.isPresent() && dup.get() > 0) {
                        throw new ApiException(
                                409, ErrorCodes.ALREADY_EXISTS, Map.of("existing_video_id", dup.get()));
                    }
                }
                VideoItemEntity entity = new VideoItemEntity();
                entity.setCreatorId(creatorId);
                entity.setSourceKey(sourceKey);
                entity.setIngestMode("URL_FETCH");
                entity.setCreatedBy(userId);
                entity.setTitle(title);
                entity.setPartTitle(meta.partTitle());
                entity.setDescription(desc);
                entity.setTagsJson(finalTagsJson);
                entity.setDurationSec(meta.durationSec());
                entity.setPubTime(meta.pubTime());
                entity.setSourceUrl(canonicalUrl);
                entity.setVideoKey("");
                entity.setAudioKey("");
                entity.setCoverKey("");
                entity.setCcKey("");
                entity.setAsrKey("");
                entity.setSpriteKey("");
                entity.setSummaryKey("");
                entity.setMediaStatus(TaskConstants.TRACK_PENDING);
                entity.setCcStatus(TaskConstants.TRACK_PENDING);
                entity.setAsrStatus(TaskConstants.TRACK_PENDING);
                entity.setSpriteStatus(TaskConstants.TRACK_PENDING);
                entity.setVisualStatus(TaskConstants.TRACK_PENDING);
                entity.setSummaryStatus(TaskConstants.TRACK_PENDING);
                entity.setNormVersion(0);
                entity.setVisualModel("");
                videoMapper.insert(entity);

                CreatedGroup cg = taskDag.createGroup(entity.getId(), taskDag.fetchDagNodes(rpc.fetchPayload()));
                return new InsertOutcome(entity.getId(), cg);
            });
        } finally {
            try {
                if (lock.isHeldByCurrentThread()) {
                    lock.unlock();
                }
            } catch (Exception ignored) {
                // best effort
            }
        }

        if (inserted == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }

        long pubTs = meta.pubTime() == null ? 0L : meta.pubTime().getEpochSecond();
        try {
            esIndex.indexMeta(
                    inserted.videoId(),
                    title,
                    meta.partTitle(),
                    canonicalUrl,
                    normalizedTags,
                    new VideoMetaIndexInfo(creatorId, platform, pubTs));
        } catch (Exception e) {
            log.error("index meta after url ingest failed video={} err={}", inserted.videoId(), e.getMessage());
        }

        orchestrator.dispatchGroup(inserted.group().groupId());
        sseBus.publish(inserted.videoId());
        return new CreatedUrlResult(
                inserted.videoId(), inserted.group().groupId(), inserted.group().taskIds(), title, meta.durationSec());
    }

    public record BatchOutcome(int created, int existing, int failed, List<BatchUrlItemResult> results) {}

    public BatchOutcome ingestBatchUrls(long userId, List<CreateVideoUrlItem> items) {
        if (items.size() > PreviewController.PREVIEW_LIMIT) {
            throw new ApiException(400, "too_many_items");
        }
        List<BatchUrlItemResult> results = new ArrayList<>(items.size());
        int created = 0;
        int existing = 0;
        int failed = 0;
        for (int i = 0; i < items.size(); i++) {
            CreateVideoUrlItem it = items.get(i);
            String trimmedUrl = it == null || it.sourceUrl() == null ? "" : it.sourceUrl().trim();
            try {
                CreatedUrlResult r = ingestSingleUrl(userId, trimmedUrl, it == null ? "" : it.title());
                created++;
                results.add(new BatchUrlItemResult(
                        i, trimmedUrl, "created", r.id(), r.groupId(), r.title(), 0L, null, null));
            } catch (ApiException e) {
                if (ErrorCodes.ALREADY_EXISTS.equals(e.getErrorCode())) {
                    existing++;
                    long existId = e.getExtra().get("existing_video_id") instanceof Number n ? n.longValue() : 0L;
                    results.add(new BatchUrlItemResult(
                            i, trimmedUrl, "already_exists", 0L, 0L, null, existId, null, null));
                } else {
                    failed++;
                    String detail = e.getExtra().get("detail") instanceof String s ? s : null;
                    results.add(new BatchUrlItemResult(
                            i, trimmedUrl, "failed", 0L, 0L, null, 0L, e.getErrorCode(), detail));
                }
            } catch (Exception e) {
                failed++;
                results.add(new BatchUrlItemResult(
                        i, trimmedUrl, "failed", 0L, 0L, null, 0L, "internal_error", e.getMessage()));
            }
        }
        return new BatchOutcome(created, existing, failed, results);
    }

    public void deleteVideo(long videoId) {
        if (videoId <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        record DelOutcome(String visualModel, Map<Long, List<Long>> groupTasks) {}
        DelOutcome out = txTemplate.execute(tx -> {
            taskDag.lockVideoOrThrow(videoId);
            if (taskRepo.countActiveByVideoId(videoId) > 0) {
                throw new ApiException(409, "tasks_in_flight");
            }
            DeleteVideoRow cur = videoRepo.findForDelete(videoId);
            String videoKey = cur.videoKey();
            String visualModel = cur.visualModel();

            String vidPrefix = ObjectKeys.videoPrefix(videoId);
            objGc.retirePrefix(ObjGcService.RETIRE_GRACE, vidPrefix);
            if (!videoKey.isEmpty() && !videoKey.startsWith(vidPrefix)) {
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, videoKey, "");
            }

            Map<Long, List<Long>> groupTasks = taskRepo.findGroupTaskIdsByVideoId(videoId);
            taskRepo.deleteByVideoId(videoId);
            videoRepo.deleteById(videoId);
            return new DelOutcome(visualModel, groupTasks);
        });

        if (out == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        out.groupTasks().forEach(live::deleteGroup);
        try {
            esIndex.deleteVideo(videoId);
        } catch (Exception e) {
            log.warn("deleteVideo remove ES docs failed video={} err={}", videoId, e.getMessage());
        }
        try {
            visualSearch.removeVideo(videoId, out.visualModel());
        } catch (Exception e) {
            log.warn("deleteVideo remove Qdrant points failed video={} err={}", videoId, e.getMessage());
        }
        sseBus.publish(videoId);
    }

    public Map<String, Object> redoSubtitleIndex(long videoId) {
        if (videoId <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        txTemplate.executeWithoutResult(tx -> {
            taskDag.lockVideoOrThrow(videoId);
            String busy = taskDag.slotConflict(
                    videoId, List.of(TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX, TaskConstants.TYPE_ASR));
            if (busy != null) {
                throw new ApiException(409, "slot_busy", Map.of("task_type", busy));
            }
        });
        try {
            esIndex.indexSubtitles(videoId, SubtitleNorm.CURRENT_NORM_VERSION);
        } catch (Exception e) {
            throw new ApiException(502, "index_error", e);
        }
        sseBus.publish(videoId);
        return Map.of("reindexed", videoId, "norm_version", SubtitleNorm.CURRENT_NORM_VERSION);
    }

    public CreatedGroup redoVideo(long videoId, String target) {
        if (videoId <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        if (target == null || (!"media".equals(target) && !REDO_STATIC_SCOPES.containsKey(target))) {
            throw new ApiException(400, "invalid_target");
        }

        CreatedGroup cg = txTemplate.execute(tx -> {
            RedoVideoRow v = videoRepo.findForRedoForUpdate(videoId)
                    .orElseThrow(() -> new ApiException(404, "video_not_found"));
            String sourceUrl = v.sourceUrl();
            String ingestMode = v.ingestMode();
            String mediaStatus = v.mediaStatus();
            String ccStatus = v.ccStatus();
            String asrStatus = v.asrStatus();
            String spriteStatus = v.spriteStatus();
            String videoKey = v.videoKey();
            String platform = v.platform();

            List<String> scope;
            List<String> slotCheck;
            Object fetchPayload = null;

            switch (target) {
                case "media" -> {
                    slotCheck = List.of(
                            TaskConstants.TYPE_FETCH,
                            TaskConstants.TYPE_DEMUX,
                            TaskConstants.TYPE_ASR,
                            TaskConstants.TYPE_SPRITE,
                            TaskConstants.TYPE_VISUAL,
                            TaskConstants.TYPE_SUMMARY);
                    if ("FILE_UPLOAD".equals(ingestMode)) {
                        if (videoKey.isEmpty()) {
                            throw new ApiException(409, "media_source_unavailable");
                        }
                        scope = List.of(
                                TaskConstants.TYPE_DEMUX,
                                TaskConstants.TYPE_ASR,
                                TaskConstants.TYPE_SPRITE,
                                TaskConstants.TYPE_VISUAL);
                    } else if ("URL_FETCH".equals(ingestMode)) {
                        fetchPayload = resolveFetchPayloadForRedo(videoId, sourceUrl, platform);
                        scope = List.of(
                                TaskConstants.TYPE_FETCH,
                                TaskConstants.TYPE_ASR,
                                TaskConstants.TYPE_SPRITE,
                                TaskConstants.TYPE_VISUAL);
                    } else {
                        throw new ApiException(409, "media_source_unavailable");
                    }
                }
                case "asr" -> {
                    if (!TaskConstants.TRACK_READY.equals(mediaStatus)) {
                        throw new ApiException(409, "media_not_ready");
                    }
                    scope = REDO_STATIC_SCOPES.get(target);
                    slotCheck = List.of(
                            TaskConstants.TYPE_FETCH,
                            TaskConstants.TYPE_DEMUX,
                            TaskConstants.TYPE_ASR,
                            TaskConstants.TYPE_SUMMARY);
                }
                case "visual" -> {
                    if (videoKey.isEmpty()) {
                        throw new ApiException(409, "media_not_ready");
                    }
                    scope = REDO_STATIC_SCOPES.get(target);
                    slotCheck = List.of(TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX, TaskConstants.TYPE_VISUAL);
                }
                case "sprite" -> {
                    if (videoKey.isEmpty()) {
                        throw new ApiException(409, "media_not_ready");
                    }
                    scope = REDO_STATIC_SCOPES.get(target);
                    slotCheck = List.of(
                            TaskConstants.TYPE_FETCH,
                            TaskConstants.TYPE_DEMUX,
                            TaskConstants.TYPE_SPRITE,
                            TaskConstants.TYPE_SUMMARY);
                }
                case "summary" -> {
                    if (!aiProviders.isLlmConfigured()) {
                        throw new ApiException(409, "llm_not_configured");
                    }
                    boolean hasSubtitles =
                            TaskConstants.TRACK_READY.equals(ccStatus) || TaskConstants.TRACK_READY.equals(asrStatus);
                    boolean canVisionSprite = TaskConstants.TRACK_READY.equals(spriteStatus)
                            && aiProviders.isLlmVisionSpriteEnabled();
                    if (!hasSubtitles && !canVisionSprite) {
                        throw new ApiException(409, "no_subtitles");
                    }
                    scope = REDO_STATIC_SCOPES.get(target);
                    slotCheck = List.of(
                            TaskConstants.TYPE_FETCH,
                            TaskConstants.TYPE_DEMUX,
                            TaskConstants.TYPE_ASR,
                            TaskConstants.TYPE_SPRITE,
                            TaskConstants.TYPE_SUMMARY);
                }
                default -> throw new ApiException(400, "invalid_target");
            }

            String busy = taskDag.slotConflict(videoId, slotCheck);
            if (busy != null) {
                throw new ApiException(409, "slot_busy", Map.of("task_type", busy));
            }
            return taskDag.createGroup(videoId, buildRedoNodes(scope, fetchPayload));
        });

        if (cg == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        orchestrator.dispatchGroup(cg.groupId());
        sseBus.publish(videoId);
        return cg;
    }

    public Map<String, Object> createSummary(long videoId) {
        if (videoId <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        if (!aiProviders.isLlmConfigured()) {
            throw new ApiException(409, "llm_not_configured");
        }
        CreatedGroup cg = txTemplate.execute(tx -> {
            taskDag.lockVideoOrThrow(videoId);
            SubtitleStatusRow cur = videoRepo.findSubtitleStatuses(videoId);
            boolean hasSubtitles = TaskConstants.TRACK_READY.equals(cur.asrStatus())
                    || TaskConstants.TRACK_READY.equals(cur.ccStatus());
            boolean canVisionSprite = TaskConstants.TRACK_READY.equals(cur.spriteStatus())
                    && aiProviders.isLlmVisionSpriteEnabled();
            if (!hasSubtitles && !canVisionSprite) {
                throw new ApiException(409, "no_subtitles");
            }
            String busy = taskDag.slotConflict(
                    videoId,
                    List.of(
                            TaskConstants.TYPE_SUMMARY,
                            TaskConstants.TYPE_FETCH,
                            TaskConstants.TYPE_DEMUX,
                            TaskConstants.TYPE_ASR,
                            TaskConstants.TYPE_SPRITE));
            if (busy != null) {
                if (TaskConstants.TYPE_SUMMARY.equals(busy)) {
                    throw new ApiException(409, "task_in_progress");
                }
                throw new ApiException(409, "slot_busy", Map.of("task_type", busy));
            }
            return taskDag.createGroup(videoId, List.of(TaskNode.of(TaskConstants.TYPE_SUMMARY)));
        });
        if (cg == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        orchestrator.dispatchGroup(cg.groupId());
        sseBus.publish(videoId);
        return Map.of("group_id", cg.groupId(), "task_id", cg.taskIds().get(TaskConstants.TYPE_SUMMARY));
    }

    public Map<String, Object> getSummary(long videoId) {
        if (videoId <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        SummaryMetaRow r = videoRepo.findSummaryMeta(videoId)
                .orElseThrow(() -> new ApiException(404, ErrorCodes.NOT_FOUND));
        String status = r.summaryStatus();
        String summaryKey = r.summaryKey();
        if (!TaskConstants.TRACK_READY.equals(status) || summaryKey.isEmpty()) {
            return Map.of("available", false);
        }
        byte[] raw;
        try {
            raw = storage.getBytes(summaryKey);
        } catch (Exception e) {
            if (S3StorageService.isNotFound(e)) {
                return Map.of("available", false);
            }
            throw new ApiException(502, ErrorCodes.STORAGE_ERROR, e);
        }
        StoredSummaryDoc doc;
        try {
            doc = mapper.readValue(raw, StoredSummaryDoc.class);
        } catch (Exception e) {
            throw new ApiException(500, "decode_error", e);
        }
        String platform = r.platform();
        String sourceUrl = r.sourceUrl();
        List<SummaryChapter> chapters = doc.chapters() == null
                ? List.of()
                : doc.chapters().stream()
                        .sorted(Comparator.comparingDouble(SummaryChapter::startSec))
                        .map(ch -> ch.withJumpUrl(UrlRules.renderJumpUrl(platform, sourceUrl, (int) ch.startSec())))
                        .toList();
        String asrKey = r.asrKey();
        String ccKey = r.ccKey();
        String spriteKey = r.spriteKey();
        String srcAsr = doc.srcAsrKey() == null ? "" : doc.srcAsrKey();
        String srcCc = doc.srcCcKey() == null ? "" : doc.srcCcKey();
        String srcSprite = doc.srcSpriteKey() == null ? "" : doc.srcSpriteKey();
        boolean stale = !srcAsr.equals(asrKey)
                || !srcCc.equals(ccKey)
                || (!srcSprite.isEmpty() && !srcSprite.equals(spriteKey));
        return Map.of(
                "available", true,
                "summary", new SummaryView(doc.overallSummary() == null ? "" : doc.overallSummary(), chapters),
                "stale", stale);
    }

    private Object resolveFetchPayloadForRedo(long videoId, String sourceUrl, String platform) {
        Optional<String> prevPayload = taskRepo.findLatestPayloadByVideoAndType(videoId, TaskConstants.TYPE_FETCH);
        if (prevPayload.isPresent() && !prevPayload.get().isBlank()) {
            try {
                Map<String, Object> pm = mapper.readValue(prevPayload.get(), new TypeReference<>() {});
                pm.remove("out_keys");
                pm.remove("dispatch_gen");
                if (!pm.isEmpty()) {
                    if (!pm.containsKey("platform") && !platform.isEmpty() && !"other".equals(platform)) {
                        pm.put("platform", platform);
                    }
                    if (!pm.containsKey("source_url") && !sourceUrl.isEmpty()) {
                        pm.put("source_url", sourceUrl);
                    }
                    return pm;
                }
            } catch (Exception ignored) {
                // rebuild from source_url
            }
        }
        if (sourceUrl.isEmpty()) {
            throw new ApiException(409, "media_source_unavailable");
        }
        ParsedIds ids = UrlRules.analyze(sourceUrl);
        if (ids == null || "other".equals(ids.platform())) {
            throw new ApiException(409, "media_source_unavailable");
        }
        Map<String, Object> out = new LinkedHashMap<>();
        out.put("platform", ids.platform());
        out.put("source_url", ids.canonicalUrl().isEmpty() ? ids.rawUrl() : ids.canonicalUrl());
        out.put("external_id", ids.externalId());
        out.put("page_no", Math.max(ids.pageNo(), 1));
        if (ids.partId() != null && !ids.partId().isEmpty()) {
            out.put("part_id", ids.partId());
        }
        return out;
    }

    private static List<TaskNode> buildRedoNodes(List<String> scope, Object fetchPayload) {
        Set<String> inScope = Set.copyOf(scope);
        List<TaskNode> nodes = new ArrayList<>(scope.size());
        for (String t : scope) {
            String status = TaskConstants.STATUS_PENDING;
            for (String in : TaskDag.inputsOf(t)) {
                if (inScope.contains(in)) {
                    status = TaskConstants.STATUS_WAITING;
                    break;
                }
            }
            Object payload = TaskConstants.TYPE_FETCH.equals(t) ? fetchPayload : null;
            nodes.add(new TaskNode(t, payload, status));
        }
        return nodes;
    }

    private long upsertCreator(String platform, String rawUid, String rawName, String rawSpaceUrl) {
        String name = rawName == null ? "" : rawName.trim();
        String uid = (rawUid == null || rawUid.trim().isEmpty()) ? name : rawUid.trim();
        if (uid.isEmpty() || name.isEmpty()) {
            throw new ApiException(502, "extractor_error");
        }
        String spaceUrl = UrlRules.isHttpUrl(rawSpaceUrl) ? rawSpaceUrl.trim() : "";
        Long id = creatorRepo.upsertAndFindId(platform, uid, name, spaceUrl);
        if (id == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        return id;
    }

    private VideoView mapVideoRow(VideoCatalogRow r, String activeSpace, boolean activeOk) {
        String visualState = aiProviders.resolveVisualState(r.visualStatus(), r.visualModel(), activeSpace, activeOk);
        return new VideoView(
                r.id(),
                r.creatorId(),
                r.creatorName(),
                r.platform(),
                r.creatorSpaceUrl(),
                r.ingestMode(),
                r.title(),
                r.partTitle(),
                r.description(),
                null,
                r.durationSec(),
                r.pubTime(),
                presign(r.coverKey()),
                presign(r.spriteKey()),
                r.hasVideo(),
                r.sourceUrl(),
                r.mediaStatus(),
                r.ccStatus(),
                r.asrStatus(),
                r.spriteStatus(),
                r.visualStatus(),
                r.summaryStatus(),
                r.normVersion(),
                r.visualModel(),
                visualState,
                r.taskStatus(),
                r.createdAt(),
                r.updatedAt());
    }

    private List<String> parseTags(String raw) {
        if (raw == null || raw.isBlank()) {
            return List.of();
        }
        try {
            return mapper.readValue(raw, new TypeReference<>() {});
        } catch (Exception e) {
            return List.of();
        }
    }

    private String presign(String key) {
        return (storage == null || key == null || key.isEmpty()) ? "" : storage.presignGet(key);
    }
}
