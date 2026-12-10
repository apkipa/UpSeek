package com.upseek.pipeline.orchestrator;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UrlRules;
import com.upseek.dal.entity.VideoTaskEntity;
import com.upseek.dal.mapper.VideoTaskMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.TaskRepository.TaskMemberBriefRow;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.MediaFactsRow;
import com.upseek.dal.repo.VideoRepository.VisualContextRow;
import com.upseek.dal.repo.VideoRepository.WorkVideoContextRow;
import com.upseek.pipeline.mq.MqMessages;
import com.upseek.pipeline.mq.MqMessages.DoneMessage;
import com.upseek.pipeline.mq.MqMessages.DoneResult;
import com.upseek.pipeline.mq.MqMessages.EventMessage;
import com.upseek.pipeline.mq.MqMessages.ModelSpec;
import com.upseek.pipeline.mq.MqMessages.OutKeys;
import com.upseek.pipeline.mq.MqMessages.SpriteMasterSpec;
import com.upseek.pipeline.mq.MqMessages.SummarySpriteSpec;
import com.upseek.pipeline.mq.MqMessages.VisualClusterPoint;
import com.upseek.pipeline.mq.MqMessages.VisualFramesSpec;
import com.upseek.pipeline.mq.MqMessages.WorkMessage;
import com.upseek.pipeline.mq.MqPublisher;
import com.upseek.pipeline.mq.UvisCodec;
import com.upseek.pipeline.mq.UvisCodec.DecodedVisualPoints;
import com.upseek.pipeline.task.SseEventBus;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.pipeline.task.TaskDag;
import com.upseek.pipeline.task.TaskLiveStore;
import com.upseek.search.EsIndexService;
import com.upseek.search.QdrantGateway;
import com.upseek.search.QdrantGateway.VisualPoint;
import com.upseek.search.SearchModels.Interval;
import com.upseek.search.SearchModels.VisualFramePayload;
import com.upseek.search.SubtitleNorm;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.ObjectKeys;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import com.upseek.system.config.SysConfigService;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import java.util.function.Predicate;
import net.javacrumbs.shedlock.spring.annotation.SchedulerLock;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;
import software.amazon.awssdk.core.ResponseInputStream;
import software.amazon.awssdk.services.s3.model.GetObjectResponse;

/**
 * Stateless Master pipeline orchestrator (DESIGN_v2 §2.1, §3.1, §3.4):
 * - Builds self-contained {@link WorkMessage} payloads under {@code FOR UPDATE} + {@link ObjGcService#stage}
 * - Processes {@code TASK_EVENT} telemetry with atomic {@code dispatch_gen} fencing
 * - Settles {@code TASK_DONE} verdicts with {@code (task_id, dispatch_gen, out_keys)} fencing,
 *   UVIS v1 Qdrant upserts, inline Elasticsearch subtitle indexing, and DAG child promotion.
 */
@Service
public class OrchestratorService {

    private static final Logger log = LoggerFactory.getLogger(OrchestratorService.class);

    private final VideoTaskMapper taskMapper;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final TaskRepository taskRepo;
    private final TransactionTemplate txTemplate;
    private final TaskDag taskDag;
    private final S3StorageService storage;
    private final ObjGcService objGc;
    private final MqPublisher publisher;
    private final EsIndexService esIndex;
    private final QdrantGateway qdrant;
    private final SysConfigService sysConfig;
    private final AiProviderService aiProviders;
    private final TaskLiveStore live;
    private final SseEventBus sseBus;
    private final ObjectMapper mapper;

    public OrchestratorService(
            VideoTaskMapper taskMapper,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            TaskRepository taskRepo,
            TransactionTemplate txTemplate,
            TaskDag taskDag,
            S3StorageService storage,
            ObjGcService objGc,
            MqPublisher publisher,
            EsIndexService esIndex,
            QdrantGateway qdrant,
            SysConfigService sysConfig,
            AiProviderService aiProviders,
            TaskLiveStore live,
            SseEventBus sseBus,
            ObjectMapper mapper) {
        this.taskMapper = taskMapper;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.taskRepo = taskRepo;
        this.txTemplate = txTemplate;
        this.taskDag = taskDag;
        this.storage = storage;
        this.objGc = objGc;
        this.publisher = publisher;
        this.esIndex = esIndex;
        this.qdrant = qdrant;
        this.sysConfig = sysConfig;
        this.aiProviders = aiProviders;
        this.live = live;
        this.sseBus = sseBus;
        this.mapper = mapper;
    }

    public void handleEvent(EventMessage evt) {
        if (evt == null || evt.taskId() <= 0) {
            return;
        }
        if (!checkEventActive(evt.taskId(), evt.dispatchGen())) {
            return;
        }
        String kind = evt.kind() == null ? "" : evt.kind();
        switch (kind) {
            case "start" -> {
                int n = taskRepo.markEventStart(evt.taskId(), evt.dispatchGen());
                if (n == 0 && !checkEventActive(evt.taskId(), evt.dispatchGen())) {
                    return;
                }
                int pct = evt.pct() > 0 ? evt.pct() : 1;
                String phase = (evt.phase() == null || evt.phase().isEmpty()) ? "执行中" : evt.phase();
                live.setProgress(evt.taskId(), pct, phase);
                if (evt.message() != null && !evt.message().isEmpty()) {
                    live.log(evt.groupId(), evt.taskId(), evt.taskType(), evt.level(), evt.message());
                }
                notifyVideo(evt.videoItemId());
            }
            case "progress" -> {
                int n = taskRepo.touchEventRunning(evt.taskId(), evt.dispatchGen());
                if (n == 0 && !checkEventActive(evt.taskId(), evt.dispatchGen())) {
                    return;
                }
                live.setProgress(evt.taskId(), evt.pct(), evt.phase());
                if (evt.message() != null && !evt.message().isEmpty()) {
                    live.log(evt.groupId(), evt.taskId(), evt.taskType(), evt.level(), evt.message());
                }
                notifyVideo(evt.videoItemId());
            }
            case "heartbeat" -> {
                int n = taskRepo.touchEventRunning(evt.taskId(), evt.dispatchGen());
                if (n == 0) {
                    checkEventActive(evt.taskId(), evt.dispatchGen());
                }
            }
            case "log" -> {
                if (evt.message() != null && !evt.message().isEmpty()) {
                    live.log(evt.groupId(), evt.taskId(), evt.taskType(), evt.level(), evt.message());
                }
                notifyVideo(evt.videoItemId());
            }
            case "retry" -> {
                int n = taskRepo.markEventRetry(
                        evt.taskId(), evt.dispatchGen(), evt.attempt(), trimReason(evt.message()));
                if (n == 0 && !checkEventActive(evt.taskId(), evt.dispatchGen())) {
                    return;
                }
                live.setProgress(evt.taskId(), evt.pct(), evt.phase());
                if (evt.message() != null && !evt.message().isEmpty()) {
                    live.log(evt.groupId(), evt.taskId(), evt.taskType(), "warn", evt.message());
                }
                notifyVideo(evt.videoItemId());
            }
            default -> {
                // ignore unknown event kinds
            }
        }
    }

    public void close(DoneMessage dm) {
        if (dm == null || dm.taskId() <= 0) {
            return;
        }
        DoneResult res = dm.safeResult();
        if (dm.error() != null && !dm.error().isEmpty()) {
            FailureOutcome fo = settleFailureGen(dm.taskId(), dm.dispatchGen(), dm.error(), TaskConstants::isSettleable);
            if (fo.staleGen()) {
                objGc.expedite(res.writtenKeys());
                cleanupTaskTmp(dm.taskId(), dm.dispatchGen());
                writeStopTombstone(dm.taskId(), dm.dispatchGen());
                return;
            }
            if (fo.row() == null || !TaskConstants.STATUS_DONE.equals(fo.row().getStatus())) {
                objGc.expedite(res.writtenKeys());
            }
            cleanupTaskTmp(dm.taskId(), dm.dispatchGen());
            if (fo.settled() || fo.row() == null || TaskConstants.isTerminal(fo.row().getStatus())) {
                writeStopTombstone(dm.taskId(), dm.dispatchGen());
            }
            if (fo.settled() && fo.row() != null) {
                live.setProgress(fo.row().getId(), 0, "失败：" + trimLive(dm.error()));
                live.log(fo.row().getGroupId(), fo.row().getId(), fo.row().getTaskType(),
                        "error", "任务失败：" + trimLive(dm.error()));
                notifyVideo(fo.row().getVideoItemId());
            }
            return;
        }

        VideoTaskEntity preRow = taskMapper.selectById(dm.taskId());
        if (preRow == null || !TaskConstants.isSettleable(preRow.getStatus()) || isStaleGen(preRow, dm.dispatchGen())) {
            if (preRow != null && isStaleGen(preRow, dm.dispatchGen())) {
                objGc.expedite(res.writtenKeys());
            } else {
                reclaimRejectedDone(preRow, res);
            }
            cleanupTaskTmp(dm.taskId(), dm.dispatchGen());
            if (preRow == null || TaskConstants.isTerminal(preRow.getStatus()) || isStaleGen(preRow, dm.dispatchGen())) {
                writeStopTombstone(dm.taskId(), dm.dispatchGen());
            }
            if (preRow != null
                    && TaskConstants.STATUS_CANCELLED.equals(preRow.getStatus())
                    && !isStaleGen(preRow, dm.dispatchGen())) {
                live.setProgress(preRow.getId(), 0, "已取消");
            }
            return;
        }

        OutKeys prePinned = taskDag.extractOutKeys(preRow.getPayloadJson());
        if (!prePinned.all().isEmpty()) {
            List<String> stale = unpinnedWrittenKeys(prePinned, res.writtenKeys());
            if (!stale.isEmpty()) {
                objGc.expedite(stale);
                cleanupTaskTmp(dm.taskId(), dm.dispatchGen());
                writeStopTombstone(dm.taskId(), dm.dispatchGen());
                return;
            }
        }

        PreparedOutputs prepared = prepareOutputs(preRow, res);

        record CommitResult(
                boolean committed,
                VideoTaskEntity row,
                String staleVisualSpace,
                List<Long> nextIds,
                List<String> rejectExpediteKeys,
                boolean expediteExplicit,
                boolean writeTombstone) {}

        CommitResult cr = txTemplate.execute(tx -> {
            if (!taskDag.lockVideoIfPresent(preRow.getVideoItemId())) {
                return new CommitResult(false, null, "", List.of(), res.writtenKeys(), true, true);
            }
            VideoTaskEntity row = taskMapper.selectByIdForUpdate(dm.taskId());
            if (row == null || !TaskConstants.isSettleable(row.getStatus()) || isStaleGen(row, dm.dispatchGen())) {
                boolean staleGen = row != null && isStaleGen(row, dm.dispatchGen());
                return new CommitResult(
                        false,
                        row,
                        "",
                        List.of(),
                        res.writtenKeys(),
                        staleGen,
                        row == null || TaskConstants.isTerminal(row.getStatus()) || staleGen);
            }
            OutKeys pinned = taskDag.extractOutKeys(row.getPayloadJson());
            if (!pinned.all().isEmpty()) {
                List<String> stale = unpinnedWrittenKeys(pinned, res.writtenKeys());
                if (!stale.isEmpty()) {
                    return new CommitResult(false, row, "", List.of(), stale, true, true);
                }
            }

            String[] staleVisualHolder = new String[] {""};
            applyFacts(row, res, prepared, pinned, staleVisualHolder);
            if (!pinned.all().isEmpty()) {
                objGc.expedite(pinned.all());
            }
            taskRepo.markTaskDone(row.getId());
            List<Long> promoted = promoteChildren(row);
            return new CommitResult(true, row, staleVisualHolder[0], promoted, List.of(), false, true);
        });

        if (cr == null || !cr.committed()) {
            if (cr != null && !cr.rejectExpediteKeys().isEmpty()) {
                if (cr.expediteExplicit() || (cr.row() != null && isStaleGen(cr.row(), dm.dispatchGen()))) {
                    objGc.expedite(cr.rejectExpediteKeys());
                } else {
                    reclaimRejectedDone(cr.row(), res);
                }
            }
            cleanupTaskTmp(dm.taskId(), dm.dispatchGen());
            if (cr == null || cr.writeTombstone()) {
                writeStopTombstone(dm.taskId(), dm.dispatchGen());
            }
            return;
        }

        VideoTaskEntity row = cr.row();
        if (cr.staleVisualSpace() != null && !cr.staleVisualSpace().isEmpty() && qdrant != null) {
            try {
                qdrant.deleteByVideoId(cr.staleVisualSpace(), row.getVideoItemId());
            } catch (Exception e) {
                log.warn("cleanup previous visual space failed video={} space={} err={}",
                        row.getVideoItemId(), cr.staleVisualSpace(), e.getMessage());
            }
        }

        if ((TaskConstants.TYPE_FETCH.equals(row.getTaskType()) || TaskConstants.TYPE_ASR.equals(row.getTaskType()))
                && esIndex != null) {
            try {
                esIndex.indexSubtitles(row.getVideoItemId(), SubtitleNorm.CURRENT_NORM_VERSION);
            } catch (Exception e) {
                log.warn("inline subtitle index failed video={} task={} err={}",
                        row.getVideoItemId(), row.getId(), e.getMessage());
            }
        }

        cleanupTaskTmp(row.getId(), dm.dispatchGen());
        writeStopTombstone(row.getId(), dm.dispatchGen());
        live.setProgress(row.getId(), 100, "完成");
        live.log(row.getGroupId(), row.getId(), row.getTaskType(), "info", "任务完成");
        notifyVideo(row.getVideoItemId());

        for (Long nextId : cr.nextIds()) {
            dispatchTask(nextId);
        }
    }

    public WorkMessage buildWorkMessage(long taskId) {
        VideoTaskEntity row = taskMapper.selectById(taskId);
        if (row == null || !TaskConstants.STATUS_PENDING.equals(row.getStatus())) {
            return null;
        }
        WorkVideoContextRow v = videoRepo.findWorkContext(row.getVideoItemId())
                .orElseThrow(() -> new IllegalStateException(
                        "BuildWorkMessage video " + row.getVideoItemId() + " not found"));
        long creatorId = v.creatorId();
        String sourceUrl = v.sourceUrl();
        String title = v.title();
        String partTitle = v.partTitle();
        String description = v.description();
        int durationSec = v.durationSec();
        long pubTs = v.pubTs();
        String tagsJson = v.tagsJson();
        String videoKey = v.videoKey();
        String audioKey = v.audioKey();
        String coverKey = v.coverKey();
        String ccKey = v.ccKey();
        String asrKey = v.asrKey();
        String spriteKey = v.spriteKey();
        String platform = v.platform();
        String creatorName = v.creatorName();

        Map<String, Object> payloadMap = parseMap(row.getPayloadJson());
        Map<String, Object> fetchParams = null;
        String biliSessdata = "";
        List<String> hotwords = null;
        ModelSpec modelSpec = null;
        VisualFramesSpec visualFrames = null;
        SpriteMasterSpec spriteSpec = null;
        SummarySpriteSpec summarySprite = null;
        String pinSpace = "";
        String pinModel = "";

        switch (row.getTaskType()) {
            case TaskConstants.TYPE_FETCH -> {
                if (!payloadMap.isEmpty()) {
                    fetchParams = payloadMap;
                }
                if (payloadMap.get("platform") instanceof String p && !p.isEmpty()) {
                    platform = p;
                }
                if (payloadMap.get("source_url") instanceof String su && !su.isEmpty() && sourceUrl.isEmpty()) {
                    sourceUrl = su;
                }
                if ("bilibili".equals(platform)) {
                    biliSessdata = sysConfig.getString("extractor.bilibili", "sessdata", "");
                }
            }
            case TaskConstants.TYPE_DEMUX -> {
                if (videoKey.isEmpty()) {
                    throw new IllegalStateException("DEMUX task missing video_item.video_key");
                }
            }
            case TaskConstants.TYPE_SPRITE -> {
                if (videoKey.isEmpty()) {
                    throw new IllegalStateException("SPRITE task missing video_item.video_key");
                }
                int minInt = sysConfig.getInt("sprite.master", "min_interval_sec", 5);
                int maxSheets = sysConfig.getInt("sprite.master", "max_sheets", 18);
                spriteSpec = new SpriteMasterSpec(minInt, maxSheets);
            }
            case TaskConstants.TYPE_ASR -> {
                hotwords = buildHotwords(creatorName, tagsJson);
                ResolvedModel asr = aiProviders.resolveAsr();
                modelSpec = new ModelSpec(
                        asr.space(), asr.driver(), asr.endpoint(), "", asr.model(), 0, 0, false);
            }
            case TaskConstants.TYPE_VISUAL -> {
                if (videoKey.isEmpty()) {
                    throw new IllegalStateException("VISUAL task missing video_item.video_key");
                }
                String pinnedSpace = payloadMap.get("space") instanceof String s ? s : "";
                ResolvedModel vis = aiProviders.resolveVisual(pinnedSpace);
                modelSpec = new ModelSpec(
                        vis.space(), vis.driver(), vis.endpoint(), vis.credential(),
                        vis.model(), vis.dim(), vis.batchSize(), false);
                if (pinnedSpace.isEmpty() && vis.space() != null && !vis.space().isEmpty()) {
                    pinSpace = vis.space();
                }
                double madThr = sysConfig.getDouble("visual.frames", "mad_threshold", 3.0);
                int maxGap = sysConfig.getInt("visual.frames", "max_gap_sec", 10);
                double tau = sysConfig.getDouble("visual.frames", "cluster_tau", 0.96);
                visualFrames = new VisualFramesSpec(madThr, maxGap, tau);
            }
            case TaskConstants.TYPE_SUMMARY -> {
                ResolvedModel llm = aiProviders.resolveLlm()
                        .orElseThrow(() -> new IllegalStateException("providers: llm active_model is not configured"));
                modelSpec = new ModelSpec(
                        llm.space(), llm.driver(), llm.endpoint(), llm.credential(),
                        llm.model(), 0, 0, llm.vision());
                if (!payloadMap.containsKey("model") && llm.model() != null && !llm.model().isEmpty()) {
                    pinModel = llm.model();
                }
                int sumMin = sysConfig.getInt("summary.sprite", "min_interval_sec", 5);
                int sumCols = sysConfig.getInt("summary.sprite", "cols", 4);
                int sumRows = sysConfig.getInt("summary.sprite", "rows", 4);
                int sumMax = sysConfig.getInt("summary.sprite", "max_sheets", 18);
                summarySprite = new SummarySpriteSpec(sumMin, sumCols, sumRows, sumMax);
            }
            default -> {
                // no extra spec
            }
        }

        final String finalPinSpace = pinSpace;
        final String finalPinModel = pinModel;
        record PinnedDispatch(long dispatchGen, OutKeys outKeys) {}

        PinnedDispatch pinned = txTemplate.execute(tx -> {
            VideoTaskEntity locked = taskMapper.selectByIdForUpdate(taskId);
            if (locked == null || !TaskConstants.STATUS_PENDING.equals(locked.getStatus())) {
                return null;
            }
            Map<String, Object> lockedMap = parseMap(locked.getPayloadJson());
            boolean dirty = false;
            long curGen = taskDag.extractDispatchGen(locked.getPayloadJson());
            if (curGen <= 0) {
                curGen = 1L;
                lockedMap.put("dispatch_gen", curGen);
                dirty = true;
            }
            if (!finalPinSpace.isEmpty() && !lockedMap.containsKey("space")) {
                lockedMap.put("space", finalPinSpace);
                dirty = true;
            }
            if (!finalPinModel.isEmpty() && !lockedMap.containsKey("model")) {
                lockedMap.put("model", finalPinModel);
                dirty = true;
            }
            OutKeys outKeys = taskDag.extractOutKeys(locked.getPayloadJson());
            if (outKeys.all().isEmpty()) {
                outKeys = allocateOutKeys(locked.getTaskType(), locked.getVideoItemId(), creatorId);
                if (!outKeys.all().isEmpty()) {
                    lockedMap.put("out_keys", outKeys);
                    dirty = true;
                }
            }
            if (dirty) {
                try {
                    String raw = mapper.writeValueAsString(lockedMap);
                    taskRepo.updatePendingPayload(locked.getId(), raw);
                } catch (Exception e) {
                    throw new IllegalStateException("pin dispatch payload failed", e);
                }
            }
            if (!outKeys.all().isEmpty()) {
                objGc.stage(ObjGcService.STAGE_GRACE, outKeys.all());
            }
            return new PinnedDispatch(curGen, outKeys);
        });

        if (pinned == null) {
            return null;
        }

        OutKeys outField = pinned.outKeys().all().isEmpty() ? null : pinned.outKeys();
        return new WorkMessage(
                MqMessages.newTraceId(),
                row.getVideoItemId(),
                row.getGroupId(),
                row.getTaskType(),
                row.getId(),
                pinned.dispatchGen(),
                creatorId,
                MqMessages.tagForType(row.getTaskType()),
                row.getRetryCount(),
                sourceUrl,
                platform,
                fetchParams,
                biliSessdata,
                videoKey,
                audioKey,
                coverKey,
                ccKey,
                asrKey,
                spriteKey,
                outField,
                creatorName,
                title,
                partTitle,
                description,
                durationSec,
                pubTs,
                hotwords,
                modelSpec,
                visualFrames,
                spriteSpec,
                summarySprite);
    }

    public boolean dispatchTask(long taskId) {
        WorkMessage wm;
        try {
            wm = buildWorkMessage(taskId);
        } catch (Exception e) {
            log.error("prepare work message failed task_id={} err={}", taskId, e.getMessage());
            failPendingTask(taskId, "dispatch_prepare_failed: " + e.getMessage());
            return false;
        }
        if (wm == null) {
            return false;
        }
        try {
            publisher.publishWork(wm);
            return true;
        } catch (Exception e) {
            log.error("publish work failed task_id={} type={} err={}", taskId, wm.taskType(), e.getMessage());
            failPendingTask(taskId, publishFailureReason(e));
            return false;
        }
    }

    public void dispatchGroup(long groupId) {
        List<Long> ids = taskRepo.findPendingIdsByGroupId(groupId);
        for (Long id : ids) {
            dispatchTask(id);
        }
    }

    public void failTask(long taskId, String reason) {
        failTaskWithGen(taskId, 0L, reason);
    }

    public void failTaskWithGen(long taskId, long dispatchGen, String reason) {
        FailureOutcome fo = settleFailureGen(taskId, dispatchGen, reason, st -> !TaskConstants.isTerminal(st));
        if (fo.staleGen()) {
            cleanupTaskTmp(taskId, dispatchGen);
            writeStopTombstone(taskId, dispatchGen);
            return;
        }
        long curGen = dispatchGen;
        if (curGen <= 0 && fo.row() != null) {
            curGen = taskDag.extractDispatchGen(fo.row().getPayloadJson());
        }
        if (fo.settled() || fo.row() == null || TaskConstants.isTerminal(fo.row().getStatus())) {
            writeStopTombstone(taskId, curGen);
        }
        if (fo.settled() && fo.row() != null) {
            cleanupTaskTmp(taskId, curGen);
            live.setProgress(fo.row().getId(), 0, "失败：" + trimLive(reason));
            live.log(fo.row().getGroupId(), fo.row().getId(), fo.row().getTaskType(),
                    "error", "任务失败：" + trimLive(reason));
            notifyVideo(fo.row().getVideoItemId());
        }
    }

    public void failPendingTask(long taskId, String reason) {
        FailureOutcome fo = settleFailureGen(taskId, 0L, reason, TaskConstants.STATUS_PENDING::equals);
        if (fo.settled() && fo.row() != null) {
            live.setProgress(fo.row().getId(), 0, "派发失败：" + trimLive(reason));
            live.log(fo.row().getGroupId(), fo.row().getId(), fo.row().getTaskType(),
                    "error", "派发失败：" + trimLive(reason));
            notifyVideo(fo.row().getVideoItemId());
        }
    }

    @Scheduled(fixedDelayString = "PT5M", initialDelayString = "PT5M")
    @SchedulerLock(name = "upseek_recover_stale", lockAtMostFor = "PT10M", lockAtLeastFor = "PT30S")
    public void recoverStale() {
        List<Long> ids = taskRepo.findStaleRunningIds();
        for (Long id : ids) {
            try {
                failTask(id, "stale_running");
            } catch (Exception e) {
                log.error("recover stale task failed task_id={} err={}", id, e.getMessage());
            }
        }
        if (!ids.isEmpty()) {
            log.warn("recovered stale running tasks count={}", ids.size());
        }
    }

    @EventListener(ApplicationReadyEvent.class)
    @SchedulerLock(name = "upseek_reconcile_pending", lockAtMostFor = "PT5M", lockAtLeastFor = "PT5S")
    public void reconcilePendingOnStartup() {
        try {
            reconcilePending();
        } catch (Exception e) {
            log.warn("reconcile pending on startup skipped: {}", e.getMessage());
        }
    }

    public int reconcilePending() {
        List<Long> ids = taskRepo.findAllPendingIds();
        int sent = 0;
        for (Long id : ids) {
            if (dispatchTask(id)) {
                sent++;
            }
        }
        if (sent > 0) {
            log.info("reconcile republished pending tasks={}", sent);
        }
        return sent;
    }

    private record PreparedOutputs(
            String video,
            String audio,
            String cover,
            String avatar,
            String cc,
            String asr,
            String sprite,
            String summary,
            String visualSpace,
            int visualDim,
            List<VisualClusterPoint> visualPoints) {}

    private PreparedOutputs prepareOutputs(VideoTaskEntity row, DoneResult res) {
        String vidPrefix = ObjectKeys.videoPrefix(row.getVideoItemId());
        String video = "";
        String audio = "";
        String cover = "";
        String avatar = "";
        String cc = "";
        String asr = "";
        String sprite = "";
        String summary = "";
        String visualSpace = "";
        int visualDim = 0;
        List<VisualClusterPoint> visualPoints = List.of();

        switch (row.getTaskType()) {
            case TaskConstants.TYPE_FETCH -> {
                if ("found".equals(res.ccState()) && (res.ccKey() == null || res.ccKey().trim().isEmpty())) {
                    throw new IllegalArgumentException("cc_state=found without cc_key");
                }
                video = checkAssetPrefix(res.videoKey(), vidPrefix, "video_key");
                audio = checkAssetPrefix(res.audioKey(), vidPrefix, "audio_key");
                cover = checkAssetPrefix(res.coverKey(), vidPrefix, "cover_key");
                avatar = checkAssetPrefix(res.avatarKey(), "avatars/", "avatar_key");
                cc = checkAssetPrefix(res.ccKey(), vidPrefix, "cc_key");
            }
            case TaskConstants.TYPE_DEMUX -> {
                audio = checkAssetPrefix(res.audioKey(), vidPrefix, "audio_key");
                cover = checkAssetPrefix(res.coverKey(), vidPrefix, "cover_key");
            }
            case TaskConstants.TYPE_ASR -> asr = checkAssetPrefix(res.asrKey(), vidPrefix, "asr_key");
            case TaskConstants.TYPE_SPRITE -> sprite = checkAssetPrefix(res.spriteKey(), vidPrefix, "sprite_key");
            case TaskConstants.TYPE_SUMMARY -> summary = checkAssetPrefix(res.summaryKey(), vidPrefix, "summary_key");
            case TaskConstants.TYPE_VISUAL -> {
                visualSpace = (res.visualSpace() != null && !res.visualSpace().isEmpty())
                        ? res.visualSpace()
                        : taskDag.extractPayloadString(row.getPayloadJson(), "space");
                visualDim = res.visualDim();
                if (res.visualTmpKey() != null && !res.visualTmpKey().isEmpty() && storage != null) {
                    DecodedVisualPoints decoded = loadVisualPoints(res.visualTmpKey());
                    visualPoints = decoded.points();
                    if (visualDim <= 0 && decoded.dim() > 0) {
                        visualDim = decoded.dim();
                    }
                }
                if (!visualPoints.isEmpty() && qdrant != null && !visualSpace.isEmpty()) {
                    int dim = visualDim > 0 ? visualDim : visualPoints.get(0).vector().length;
                    qdrant.ensureCollection(visualSpace, dim);
                }
            }
            default -> {
                // no outputs
            }
        }
        return new PreparedOutputs(
                video, audio, cover, avatar, cc, asr, sprite, summary, visualSpace, visualDim, visualPoints);
    }

    private DecodedVisualPoints loadVisualPoints(String key) {
        try (ResponseInputStream<GetObjectResponse> stream = storage.openStream(key)) {
            Long len = stream.response().contentLength();
            if (len != null && len > UvisCodec.MAX_VISUAL_BIN_BYTES) {
                throw new IllegalArgumentException("object size " + len + " exceeds maxVisualBinBytes");
            }
            return UvisCodec.readVisualPoints(stream, UvisCodec.MAX_VISUAL_BIN_BYTES);
        } catch (RuntimeException e) {
            throw e;
        } catch (Exception e) {
            throw new IllegalStateException("read visual points " + key + ": " + e.getMessage(), e);
        }
    }

    private void applyFacts(
            VideoTaskEntity row,
            DoneResult res,
            PreparedOutputs p,
            OutKeys pinned,
            String[] staleVisualHolder) {
        switch (row.getTaskType()) {
            case TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX -> {
                MediaFactsRow cur = videoRepo.findMediaFacts(row.getVideoItemId());
                long creatorId = cur.creatorId();
                String oldVideo = cur.videoKey();
                String oldAudio = cur.audioKey();
                String oldCover = cur.coverKey();
                String oldCc = cur.ccKey();
                int curDuration = cur.durationSec();

                String finalVideo = !p.video().isEmpty() ? p.video() : oldVideo;
                if (finalVideo.isEmpty()) {
                    throw new IllegalStateException("applyFacts(" + row.getTaskType() + "): missing video_key");
                }
                String finalAudio = p.audio();
                String finalCover = !p.cover().isEmpty() ? p.cover() : oldCover;
                int finalDuration = (res.durationSec() != null && res.durationSec() > 0)
                        ? (int) Math.round(res.durationSec())
                        : curDuration;

                videoRepo.updateMediaFacts(
                        row.getVideoItemId(),
                        TaskConstants.TRACK_READY,
                        finalVideo,
                        finalAudio,
                        finalCover,
                        finalDuration);
                disarmKeys(pinned, p.video(), p.audio(), p.cover());
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldVideo, finalVideo);
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldAudio, finalAudio);
                if (!p.cover().isEmpty()) {
                    objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldCover, finalCover);
                }

                if (!p.avatar().isEmpty()) {
                    String oldAvatar = creatorRepo.lockAvatarKeyById(creatorId);
                    if (!p.avatar().equals(oldAvatar)) {
                        creatorRepo.updateAvatarKey(creatorId, p.avatar());
                        disarmKeys(pinned, p.avatar());
                        objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldAvatar, p.avatar());
                    }
                }
                if (UrlRules.isHttpUrl(res.ownerSpace())) {
                    creatorRepo.fillEmptySpaceUrlById(res.ownerSpace(), creatorId);
                }

                String ccState = res.ccState() == null ? "" : res.ccState();
                if ("found".equals(ccState)) {
                    videoRepo.updateCcTrack(row.getVideoItemId(), TaskConstants.TRACK_READY, p.cc());
                    disarmKeys(pinned, p.cc());
                    objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldCc, p.cc());
                } else if ("absent".equals(ccState)) {
                    videoRepo.updateCcTrack(row.getVideoItemId(), TaskConstants.TRACK_EMPTY, "");
                    objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldCc, "");
                }
            }
            case TaskConstants.TYPE_ASR -> {
                String oldAsr = videoRepo.findAsrKey(row.getVideoItemId());
                String status = p.asr().isEmpty() ? TaskConstants.TRACK_EMPTY : TaskConstants.TRACK_READY;
                videoRepo.updateAsrTrack(row.getVideoItemId(), status, p.asr());
                if (!p.asr().isEmpty()) {
                    disarmKeys(pinned, p.asr());
                }
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldAsr, p.asr());
            }
            case TaskConstants.TYPE_SPRITE -> {
                String oldSprite = videoRepo.findSpriteKey(row.getVideoItemId());
                String status = p.sprite().isEmpty() ? TaskConstants.TRACK_EMPTY : TaskConstants.TRACK_READY;
                int backfillDur = (res.durationSec() != null && res.durationSec() > 0)
                        ? (int) Math.round(res.durationSec())
                        : 0;
                videoRepo.updateSpriteTrack(row.getVideoItemId(), status, p.sprite(), backfillDur);
                if (!p.sprite().isEmpty()) {
                    disarmKeys(pinned, p.sprite());
                }
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldSprite, p.sprite());
            }
            case TaskConstants.TYPE_VISUAL -> {
                VisualContextRow cur = videoRepo.findVisualContext(row.getVideoItemId());
                long creatorId = cur.creatorId();
                long pubTs = cur.pubTs();
                String oldVisualModel = cur.visualModel();
                String platform = cur.platform();

                if (!oldVisualModel.isEmpty() && !oldVisualModel.equals(p.visualSpace())) {
                    staleVisualHolder[0] = oldVisualModel;
                }
                if (qdrant != null && !p.visualSpace().isEmpty()) {
                    qdrant.deleteByVideoId(p.visualSpace(), row.getVideoItemId());
                    if (!p.visualPoints().isEmpty()) {
                        List<VisualPoint> pts = new ArrayList<>(p.visualPoints().size());
                        for (VisualClusterPoint cp : p.visualPoints()) {
                            UUID id = (cp.id() != null && !cp.id().isEmpty())
                                    ? UUID.fromString(cp.id())
                                    : UUID.randomUUID();
                            List<Interval> ivs = cp.intervals() == null
                                    ? List.of()
                                    : cp.intervals().stream()
                                            .map(iv -> new Interval(iv.startSec(), iv.endSec()))
                                            .toList();
                            pts.add(new VisualPoint(
                                    id,
                                    cp.vector(),
                                    new VisualFramePayload(
                                            row.getVideoItemId(),
                                            creatorId,
                                            platform,
                                            pubTs,
                                            cp.frameCount(),
                                            cp.repSec(),
                                            ivs)));
                        }
                        qdrant.upsertPoints(p.visualSpace(), pts);
                    }
                }
                String vStatus = p.visualPoints().isEmpty() ? TaskConstants.TRACK_EMPTY : TaskConstants.TRACK_READY;
                videoRepo.updateVisualTrack(row.getVideoItemId(), vStatus, p.visualSpace());
            }
            case TaskConstants.TYPE_SUMMARY -> {
                String oldSummary = videoRepo.findSummaryKey(row.getVideoItemId());
                String status = p.summary().isEmpty() ? TaskConstants.TRACK_EMPTY : TaskConstants.TRACK_READY;
                videoRepo.updateSummaryTrack(row.getVideoItemId(), status, p.summary());
                if (!p.summary().isEmpty()) {
                    disarmKeys(pinned, p.summary());
                }
                objGc.retireReplaced(ObjGcService.RETIRE_GRACE, oldSummary, p.summary());
            }
            default -> {
                // no-op
            }
        }
    }

    private List<Long> promoteChildren(VideoTaskEntity parent) {
        List<Long> promoted = new ArrayList<>(2);
        for (String child : TaskDag.childrenOf(parent.getTaskType())) {
            Optional<TaskMemberBriefRow> optChild = taskRepo.findLatestMemberBrief(parent.getGroupId(), child);
            if (optChild.isEmpty()) {
                continue;
            }
            TaskMemberBriefRow childRow = optChild.get();
            if (!TaskConstants.STATUS_WAITING.equals(childRow.status())) {
                continue;
            }
            boolean ready = true;
            boolean busted = false;
            for (String inType : TaskDag.inputsOf(child)) {
                String st = memberStatus(parent.getGroupId(), inType);
                if (st.isEmpty() || TaskConstants.STATUS_DONE.equals(st)) {
                    // absent or done
                } else if (TaskConstants.STATUS_FAILED.equals(st) || TaskConstants.STATUS_CANCELLED.equals(st)) {
                    busted = true;
                } else {
                    ready = false;
                }
            }
            if (busted) {
                taskRepo.markTaskFailed(childRow.id(), "upstream_failed");
                continue;
            }
            if (ready) {
                taskRepo.markTaskPending(childRow.id());
                promoted.add(childRow.id());
            }
        }
        return promoted;
    }

    private void failDescendants(long groupId, String parentType) {
        for (String child : TaskDag.childrenOf(parentType)) {
            Optional<TaskMemberBriefRow> optChild = taskRepo.findLatestMemberBrief(groupId, child);
            if (optChild.isEmpty()) {
                continue;
            }
            TaskMemberBriefRow childRow = optChild.get();
            if (TaskConstants.isTerminal(childRow.status())) {
                continue;
            }
            taskRepo.markTaskFailed(childRow.id(), "upstream_failed");
            objGc.expediteAfter(ObjGcService.CANCEL_GRACE, taskDag.extractOutKeys(childRow.payloadJson()).all());
            failDescendants(groupId, child);
        }
    }

    private String memberStatus(long groupId, String taskType) {
        return taskRepo.findLatestMemberStatus(groupId, taskType).orElse("");
    }

    private record FailureOutcome(VideoTaskEntity row, boolean settled, boolean staleGen) {}

    private FailureOutcome settleFailureGen(
            long taskId, long msgGen, String reason, Predicate<String> allow) {
        FailureOutcome res = txTemplate.execute(tx -> {
            VideoTaskEntity pre = taskMapper.selectById(taskId);
            if (pre == null) {
                return new FailureOutcome(null, false, false);
            }
            if (msgGen > 0 && isStaleGen(pre, msgGen)) {
                return new FailureOutcome(pre, false, true);
            }
            if (!allow.test(pre.getStatus())) {
                return new FailureOutcome(pre, false, false);
            }
            if (!taskDag.lockVideoIfPresent(pre.getVideoItemId())) {
                return new FailureOutcome(null, false, false);
            }
            VideoTaskEntity row = taskMapper.selectByIdForUpdate(taskId);
            if (row == null) {
                return new FailureOutcome(null, false, false);
            }
            if (msgGen > 0 && isStaleGen(row, msgGen)) {
                return new FailureOutcome(row, false, true);
            }
            if (!allow.test(row.getStatus())) {
                return new FailureOutcome(row, false, false);
            }
            taskRepo.markTaskFailed(row.getId(), trimReason(reason));
            objGc.expediteAfter(ObjGcService.CANCEL_GRACE, taskDag.extractOutKeys(row.getPayloadJson()).all());
            failDescendants(row.getGroupId(), row.getTaskType());
            return new FailureOutcome(row, true, false);
        });
        return res == null ? new FailureOutcome(null, false, false) : res;
    }

    private void disarmKeys(OutKeys pinned, String... keys) {
        if (!pinned.all().isEmpty()) {
            objGc.disarmStaged(keys);
        } else {
            objGc.disarm(keys);
        }
    }

    private void reclaimRejectedDone(VideoTaskEntity row, DoneResult res) {
        if (row == null) {
            objGc.expedite(res.writtenKeys());
            return;
        }
        switch (row.getStatus()) {
            case TaskConstants.STATUS_FAILED, TaskConstants.STATUS_CANCELLED -> {
                objGc.expediteAfter(ObjGcService.CANCEL_GRACE, taskDag.extractOutKeys(row.getPayloadJson()).all());
                objGc.expedite(res.writtenKeys());
            }
            case TaskConstants.STATUS_WAITING -> objGc.expedite(res.writtenKeys());
            case TaskConstants.STATUS_DONE -> {
                OutKeys pinned = taskDag.extractOutKeys(row.getPayloadJson());
                List<String> extra = unpinnedWrittenKeys(pinned, res.writtenKeys());
                if (!extra.isEmpty()) {
                    objGc.expedite(extra);
                }
            }
            default -> {
                // no-op
            }
        }
    }

    private boolean checkEventActive(long taskId, long evtGen) {
        VideoTaskEntity row = taskMapper.selectById(taskId);
        if (row == null || TaskConstants.isTerminal(row.getStatus()) || isStaleGen(row, evtGen)) {
            writeStopTombstone(taskId, evtGen);
            return false;
        }
        return TaskConstants.isSettleable(row.getStatus());
    }

    private boolean isStaleGen(VideoTaskEntity row, long msgGen) {
        if (row == null) {
            return false;
        }
        long curGen = taskDag.extractDispatchGen(row.getPayloadJson());
        return curGen > 0 && msgGen != curGen;
    }

    public void writeStopTombstone(long taskId, long dispatchGen) {
        if (storage == null || taskId <= 0) {
            return;
        }
        try {
            storage.putBytes(
                    ObjectKeys.tmpCancelKey(taskId, dispatchGen),
                    "1".getBytes(StandardCharsets.UTF_8),
                    "text/plain");
        } catch (Exception e) {
            log.debug("writeStopTombstone failed task={} gen={} err={}", taskId, dispatchGen, e.getMessage());
        }
    }

    private void cleanupTaskTmp(long taskId, long dispatchGen) {
        if (storage == null || taskId <= 0) {
            return;
        }
        try {
            storage.deleteTmpPrefix(ObjectKeys.tmpGenPrefix(taskId, dispatchGen));
        } catch (Exception e) {
            log.debug("cleanupTaskTmp failed task={} gen={} err={}", taskId, dispatchGen, e.getMessage());
        }
    }

    private void notifyVideo(long videoId) {
        if (sseBus != null && videoId > 0) {
            sseBus.publish(videoId);
        }
    }

    private static OutKeys allocateOutKeys(String taskType, long videoId, long creatorId) {
        String tok = ObjectKeys.newToken();
        return switch (taskType) {
            case TaskConstants.TYPE_FETCH -> new OutKeys(
                    ObjectKeys.videoAssetKey(videoId, "video", tok, "m4s"),
                    ObjectKeys.videoAssetKey(videoId, "audio", tok, "m4s"),
                    ObjectKeys.videoAssetKey(videoId, "cover", tok, "webp"),
                    ObjectKeys.creatorAvatarKey(creatorId, tok),
                    ObjectKeys.videoAssetKey(videoId, "cc", tok, "json"),
                    "",
                    "",
                    "");
            case TaskConstants.TYPE_DEMUX -> new OutKeys(
                    "",
                    ObjectKeys.videoAssetKey(videoId, "audio", tok, "mka"),
                    ObjectKeys.videoAssetKey(videoId, "cover", tok, "webp"),
                    "",
                    "",
                    "",
                    "",
                    "");
            case TaskConstants.TYPE_ASR -> new OutKeys(
                    "", "", "", "", "", ObjectKeys.videoAssetKey(videoId, "asr", tok, "json"), "", "");
            case TaskConstants.TYPE_SPRITE -> new OutKeys(
                    "", "", "", "", "", "", ObjectKeys.videoAssetKey(videoId, "sprite", tok, "pack"), "");
            case TaskConstants.TYPE_SUMMARY -> new OutKeys(
                    "", "", "", "", "", "", "", ObjectKeys.videoAssetKey(videoId, "summary", tok, "json"));
            default -> OutKeys.empty();
        };
    }

    private static List<String> unpinnedWrittenKeys(OutKeys pinned, List<String> written) {
        List<String> out = new ArrayList<>();
        for (String k : written) {
            if (k != null && !k.isEmpty() && !pinned.contains(k)) {
                out.add(k);
            }
        }
        return out;
    }

    private static String checkAssetPrefix(String key, String prefix, String field) {
        String k = key == null ? "" : key.trim();
        if (k.isEmpty()) {
            return "";
        }
        if (!k.startsWith(prefix) || k.contains("..")) {
            throw new IllegalArgumentException("invalid " + field + " \"" + k + "\" (want prefix \"" + prefix + "\")");
        }
        return k;
    }

    public List<String> buildHotwords(String creatorName, String tagsJson) {
        List<String> out = new ArrayList<>(8);
        if (creatorName != null && !creatorName.isEmpty()) {
            out.add(creatorName);
        }
        if (tagsJson != null && !tagsJson.isBlank()) {
            try {
                List<String> tags = mapper.readValue(tagsJson, new TypeReference<>() {});
                for (String tag : tags) {
                    if (tag != null && !tag.isEmpty() && tag.codePointCount(0, tag.length()) <= 15) {
                        out.add(tag);
                    }
                }
            } catch (Exception ignored) {
                // ignore malformed tags
            }
        }
        return out;
    }

    private Map<String, Object> parseMap(String raw) {
        if (raw == null || raw.isBlank()) {
            return new LinkedHashMap<>();
        }
        try {
            return mapper.readValue(raw, new TypeReference<>() {});
        } catch (Exception e) {
            return new LinkedHashMap<>();
        }
    }

    private static String publishFailureReason(Exception err) {
        String msg = "publish_failed: " + (err.getMessage() == null ? err.getClass().getSimpleName() : err.getMessage());
        return msg.length() > 480 ? msg.substring(0, 480) : msg;
    }

    private static String trimReason(String msg) {
        if (msg == null) {
            return "";
        }
        return msg.length() > 1000 ? msg.substring(0, 1000) : msg;
    }

    private static String trimLive(String msg) {
        if (msg == null) {
            return "";
        }
        return msg.length() > 200 ? msg.substring(0, 200) : msg;
    }
}
