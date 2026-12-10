package com.upseek.pipeline.task;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.dal.entity.VideoTaskEntity;
import com.upseek.dal.mapper.VideoTaskMapper;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.TaskRepository.TaskGroupMemberRow;
import com.upseek.dal.repo.TaskRepository.TaskSnapshotRow;
import com.upseek.dal.repo.TaskRepository.TaskSummaryStatsRow;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.VideoSnapshotRow;
import com.upseek.pipeline.orchestrator.OrchestratorService;
import com.upseek.pipeline.task.SseEventBus.Subscription;
import com.upseek.pipeline.task.TaskDag.RetryPayload;
import com.upseek.pipeline.task.TaskLiveStore.Progress;
import com.upseek.search.SubtitleNorm;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import jakarta.servlet.http.HttpServletResponse;
import java.io.PrintWriter;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Task Center query, retry/cancel/cleanup/delete operations, video snapshot builder,
 * and Virtual-Thread SSE stream loops matching Go's {@code task_ops.go} & {@code events_handlers.go}.
 */
@Service
public class TaskService {

    private static final long TASK_EVENTS_COOLDOWN_MS = 150L;
    private static final long SSE_PING_MS = 15_000L;

    public record TaskMemberView(
            long id,
            String type,
            String status,
            int retryCount,
            @JsonInclude(JsonInclude.Include.ALWAYS) String errorMsg,
            int progress,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String progressText) {}

    public record TaskGroupView(
            long groupId,
            long videoItemId,
            String entryType,
            String status,
            String title,
            String creatorName,
            String updatedAt,
            List<TaskMemberView> members) {}

    public record TaskSummaryCounts(int processing, int retryable, int done, int terminal) {}

    public record TaskListResponse(
            List<TaskGroupView> items, int total, int page, int size, TaskSummaryCounts summary) {}

    public record TaskSnapshot(
            long id,
            long groupId,
            String type,
            String status,
            int retryCount,
            @JsonInclude(JsonInclude.Include.ALWAYS) String errorMsg,
            int progress,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String progressText) {}

    public record VideoSnapshot(
            long videoItemId,
            int durationSec,
            boolean hasVideo,
            String coverUrl,
            String spriteUrl,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String spriteStatus,
            String visualStatus,
            String visualState,
            String visualModel,
            String summaryStatus,
            int normVersion,
            Map<String, Boolean> tracks,
            List<TaskSnapshot> tasks,
            long groupId,
            long failedGroupId,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) List<Long> failedGroups) {}

    public record RetryResult(long groupId, List<Long> reset, long videoId) {}

    public record CleanupResult(int deletedGroups, int deletedTasks) {}

    public record RetryFailedResult(int retriedGroups, int resetTasks) {}

    private final VideoTaskMapper taskMapper;
    private final VideoRepository videoRepo;
    private final TaskRepository taskRepo;
    private final TransactionTemplate txTemplate;
    private final TaskDag taskDag;
    private final OrchestratorService orchestrator;
    private final ObjGcService objGc;
    private final S3StorageService storage;
    private final AiProviderService aiProviders;
    private final TaskLiveStore live;
    private final SseEventBus sseBus;
    private final ObjectMapper mapper;

    public TaskService(
            VideoTaskMapper taskMapper,
            VideoRepository videoRepo,
            TaskRepository taskRepo,
            TransactionTemplate txTemplate,
            TaskDag taskDag,
            OrchestratorService orchestrator,
            ObjGcService objGc,
            S3StorageService storage,
            AiProviderService aiProviders,
            TaskLiveStore live,
            SseEventBus sseBus,
            ObjectMapper mapper) {
        this.taskMapper = taskMapper;
        this.videoRepo = videoRepo;
        this.taskRepo = taskRepo;
        this.txTemplate = txTemplate;
        this.taskDag = taskDag;
        this.orchestrator = orchestrator;
        this.objGc = objGc;
        this.storage = storage;
        this.aiProviders = aiProviders;
        this.live = live;
        this.sseBus = sseBus;
        this.mapper = mapper;
    }

    public TaskListResponse listTasks(long videoId, int page, int size) {
        int safePage = Math.max(1, page);
        int safeSize = Math.max(1, Math.min(size, 100));
        TaskSummaryCounts summary = queryTaskSummary(videoId);
        int total = taskRepo.countDistinctGroups(videoId);
        if (total == 0) {
            return new TaskListResponse(List.of(), 0, safePage, safeSize, summary);
        }
        int maxPage = (total + safeSize - 1) / safeSize;
        if (safePage > maxPage) {
            safePage = maxPage;
        }
        int offset = (safePage - 1) * safeSize;
        List<Long> groupIds = taskRepo.listGroupIdsPage(videoId, safeSize, offset);
        if (groupIds.isEmpty()) {
            return new TaskListResponse(List.of(), total, safePage, safeSize, summary);
        }

        List<TaskGroupMemberRow> rows = taskRepo.listGroupMembersWithMeta(groupIds);

        class GroupAcc {
            final long groupId;
            final long videoItemId;
            final String title;
            final String creatorName;
            final boolean hasVideo;
            Instant latest;
            final List<TaskMemberView> members = new ArrayList<>();

            GroupAcc(long groupId, long videoItemId, String title, String creatorName, boolean hasVideo, Instant latest) {
                this.groupId = groupId;
                this.videoItemId = videoItemId;
                this.title = title;
                this.creatorName = creatorName;
                this.hasVideo = hasVideo;
                this.latest = latest;
            }
        }

        List<Long> order = new ArrayList<>(groupIds.size());
        Map<Long, GroupAcc> groups = new LinkedHashMap<>();
        List<Long> allTaskIds = new ArrayList<>();
        Set<Long> videoSet = new LinkedHashSet<>();

        for (TaskGroupMemberRow r : rows) {
            GroupAcc acc = groups.get(r.groupId());
            if (acc == null) {
                acc = new GroupAcc(r.groupId(), r.videoItemId(), r.title(), r.creatorName(), r.hasVideo(), r.updatedAt());
                groups.put(r.groupId(), acc);
                order.add(r.groupId());
            } else if (r.updatedAt() != null && (acc.latest == null || r.updatedAt().isAfter(acc.latest))) {
                acc.latest = r.updatedAt();
            }
            acc.members.add(new TaskMemberView(r.id(), r.taskType(), r.status(), r.retryCount(), r.errorMsg(), 0, ""));
            allTaskIds.add(r.id());
            videoSet.add(r.videoItemId());
        }

        Map<Long, Progress> liveProgress = live.progressFor(allTaskIds);
        Map<String, Long> currentHeads = taskRepo.findCurrentSlotHeads(videoSet);

        List<TaskGroupView> items = new ArrayList<>(order.size());
        for (Long gid : order) {
            GroupAcc acc = groups.get(gid);
            List<TaskMemberView> hydratedMembers = acc.members.stream()
                    .map(m -> {
                        Progress p = liveProgress.get(m.id());
                        return p == null
                                ? m
                                : new TaskMemberView(
                                        m.id(), m.type(), m.status(), m.retryCount(), m.errorMsg(), p.percent(), p.text());
                    })
                    .toList();
            String entryType = hydratedMembers.isEmpty() ? "" : hydratedMembers.get(0).type();
            String aggStatus = aggregateStatus(acc.videoItemId, acc.hasVideo, hydratedMembers, currentHeads);
            String updStr = acc.latest == null ? "" : acc.latest.toString();
            items.add(new TaskGroupView(
                    acc.groupId,
                    acc.videoItemId,
                    entryType,
                    aggStatus,
                    acc.title,
                    acc.creatorName,
                    updStr,
                    hydratedMembers));
        }
        return new TaskListResponse(items, total, safePage, safeSize, summary);
    }

    public RetryResult retryGroup(long groupId) {
        record InternalOutcome(int httpStatus, String errorCode, List<Long> reset, long videoId,
                List<Long> pendingIds, List<long[]> oldStops) {}

        InternalOutcome res = txTemplate.execute(tx -> {
            Optional<Long> optVid = taskRepo.findVideoIdByGroupId(groupId);
            if (optVid.isEmpty()) {
                return new InternalOutcome(404, ErrorCodes.NOT_FOUND, List.of(), 0L, List.of(), List.of());
            }
            long videoId = optVid.get();
            if (!taskDag.lockVideoIfPresent(videoId)) {
                return new InternalOutcome(404, ErrorCodes.NOT_FOUND, List.of(), 0L, List.of(), List.of());
            }
            List<VideoTaskEntity> members = taskMapper.selectGroupForUpdate(groupId);
            if (members.isEmpty()) {
                return new InternalOutcome(404, ErrorCodes.NOT_FOUND, List.of(), 0L, List.of(), List.of());
            }

            List<VideoTaskEntity> failed = new ArrayList<>();
            for (VideoTaskEntity m : members) {
                if (TaskConstants.STATUS_CANCELLED.equals(m.getStatus())) {
                    return new InternalOutcome(409, "record_cancelled", List.of(), 0L, List.of(), List.of());
                }
                if (TaskConstants.STATUS_FAILED.equals(m.getStatus())) {
                    failed.add(m);
                }
            }
            if (failed.isEmpty()) {
                return new InternalOutcome(409, "no_failed_members", List.of(), 0L, List.of(), List.of());
            }

            List<VideoTaskEntity> retryable = new ArrayList<>();
            Set<String> beingReset = new LinkedHashSet<>();
            Set<String> conflictSlots = new LinkedHashSet<>();
            for (VideoTaskEntity m : failed) {
                Optional<Long> head = taskRepo.findMaxTaskIdByVideoAndType(videoId, m.getTaskType());
                if (head.isEmpty() || head.get() != m.getId()) {
                    continue;
                }
                retryable.add(m);
                beingReset.add(m.getTaskType());
                conflictSlots.addAll(TaskDag.conflictingSlotsFor(m.getTaskType()));
            }
            if (retryable.isEmpty()) {
                return new InternalOutcome(409, "superseded_by_newer_dispatch", List.of(), 0L, List.of(), List.of());
            }
            String busy = taskDag.slotConflict(videoId, conflictSlots);
            if (busy != null) {
                return new InternalOutcome(409, "slot_busy", List.of(), 0L, List.of(), List.of());
            }

            List<Long> reset = new ArrayList<>(retryable.size());
            List<Long> pendingIds = new ArrayList<>();
            List<long[]> oldStops = new ArrayList<>();

            for (VideoTaskEntity m : retryable) {
                String status = TaskConstants.STATUS_PENDING;
                for (String inType : TaskDag.inputsOf(m.getTaskType())) {
                    if (beingReset.contains(inType)) {
                        status = TaskConstants.STATUS_WAITING;
                        break;
                    }
                    Optional<String> stOpt = taskRepo.findLatestMemberStatus(groupId, inType);
                    if (stOpt.isPresent()) {
                        String st = stOpt.get();
                        if (!TaskConstants.STATUS_DONE.equals(st) && !TaskConstants.isTerminal(st)) {
                            status = TaskConstants.STATUS_WAITING;
                            break;
                        }
                    }
                }
                RetryPayload rp = taskDag.prepareRetryPayload(m.getPayloadJson());
                if (!rp.oldOutKeys().isEmpty()) {
                    objGc.expediteAfter(ObjGcService.CANCEL_GRACE, rp.oldOutKeys());
                }
                taskRepo.resetTaskForRetry(m.getId(), status, rp.cleanedJson());
                reset.add(m.getId());
                if (rp.oldGen() > 0) {
                    oldStops.add(new long[] {m.getId(), rp.oldGen()});
                }
                if (TaskConstants.STATUS_PENDING.equals(status)) {
                    pendingIds.add(m.getId());
                }
            }
            return new InternalOutcome(0, "", reset, videoId, pendingIds, oldStops);
        });

        if (res == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        if (res.httpStatus() != 0) {
            throw new ApiException(res.httpStatus(), res.errorCode());
        }
        live.clearProgress(res.reset());
        for (long[] os : res.oldStops()) {
            orchestrator.writeStopTombstone(os[0], os[1]);
        }
        for (Long pid : res.pendingIds()) {
            orchestrator.dispatchTask(pid);
        }
        sseBus.publish(res.videoId());
        return new RetryResult(groupId, res.reset(), res.videoId());
    }

    public int cancelGroup(long groupId) {
        record CancelOutcome(int cancelled, long videoId, List<long[]> targets) {}
        CancelOutcome res = txTemplate.execute(tx -> {
            Optional<Long> optVid = taskRepo.findVideoIdByGroupId(groupId);
            if (optVid.isEmpty()) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            long videoId = optVid.get();
            taskDag.lockVideoIfPresent(videoId);
            List<VideoTaskEntity> members = taskMapper.selectGroupForUpdate(groupId);
            if (members.isEmpty()) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            List<VideoTaskEntity> nonTerminal = members.stream()
                    .filter(m -> !TaskConstants.isTerminal(m.getStatus()))
                    .toList();
            if (nonTerminal.isEmpty()) {
                throw new ApiException(409, "record_already_terminal");
            }
            int updated = taskRepo.cancelNonTerminalInGroup(groupId);
            List<long[]> targets = new ArrayList<>(nonTerminal.size());
            for (VideoTaskEntity m : nonTerminal) {
                List<String> keys = taskDag.extractOutKeys(m.getPayloadJson()).all();
                if (!keys.isEmpty()) {
                    objGc.expediteAfter(ObjGcService.CANCEL_GRACE, keys);
                }
                targets.add(new long[] {m.getId(), taskDag.extractDispatchGen(m.getPayloadJson())});
            }
            return new CancelOutcome(updated, videoId, targets);
        });
        if (res == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        for (long[] t : res.targets()) {
            orchestrator.writeStopTombstone(t[0], t[1]);
        }
        sseBus.publish(res.videoId());
        return res.cancelled();
    }

    public int deleteGroup(long groupId) {
        record DeleteOutcome(int deleted, long videoId, List<Long> taskIds) {}
        DeleteOutcome res = txTemplate.execute(tx -> {
            Optional<Long> optVid = taskRepo.findVideoIdByGroupId(groupId);
            if (optVid.isEmpty()) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            long videoId = optVid.get();
            taskDag.lockVideoIfPresent(videoId);
            List<VideoTaskEntity> members = taskMapper.selectGroupForUpdate(groupId);
            if (members.isEmpty()) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            List<Long> ids = new ArrayList<>(members.size());
            for (VideoTaskEntity m : members) {
                if (!TaskConstants.isTerminal(m.getStatus())) {
                    throw new ApiException(409, "record_not_terminal");
                }
                ids.add(m.getId());
            }
            taskRepo.deleteByGroupId(groupId);
            return new DeleteOutcome(members.size(), videoId, ids);
        });
        if (res == null) {
            throw new ApiException(500, ErrorCodes.DB_ERROR);
        }
        live.deleteGroup(groupId, res.taskIds());
        sseBus.publish(res.videoId());
        return res.deleted();
    }

    public CleanupResult cleanupTasks(String scope, long videoItemId) {
        boolean onlyDone = "done".equals(scope);
        List<Long> candidates = taskRepo.findCleanupCandidateGroupIds(onlyDone, videoItemId);

        int deletedGroups = 0;
        int deletedTasks = 0;
        Set<Long> touchedVideos = new LinkedHashSet<>();

        for (Long gid : candidates) {
            record TryDel(boolean ok, int count, long videoId, List<Long> ids) {}
            TryDel td = txTemplate.execute(tx -> {
                Optional<Long> optVid = taskRepo.findVideoIdByGroupId(gid);
                if (optVid.isEmpty()) {
                    return new TryDel(false, 0, 0L, List.of());
                }
                long vid = optVid.get();
                taskDag.lockVideoIfPresent(vid);
                List<VideoTaskEntity> members = taskMapper.selectGroupForUpdate(gid);
                if (members.isEmpty()) {
                    return new TryDel(false, 0, 0L, List.of());
                }
                List<Long> ids = new ArrayList<>(members.size());
                for (VideoTaskEntity m : members) {
                    if (!TaskConstants.isTerminal(m.getStatus())) {
                        return new TryDel(false, 0, 0L, List.of());
                    }
                    if (onlyDone && !TaskConstants.STATUS_DONE.equals(m.getStatus())) {
                        return new TryDel(false, 0, 0L, List.of());
                    }
                    ids.add(m.getId());
                }
                taskRepo.deleteByGroupId(gid);
                return new TryDel(true, members.size(), vid, ids);
            });
            if (td != null && td.ok()) {
                live.deleteGroup(gid, td.ids());
                deletedGroups++;
                deletedTasks += td.count();
                if (td.videoId() > 0) {
                    touchedVideos.add(td.videoId());
                }
            }
        }
        if (!touchedVideos.isEmpty()) {
            touchedVideos.forEach(sseBus::publish);
        } else if (deletedGroups > 0) {
            sseBus.publish(0L);
        }
        return new CleanupResult(deletedGroups, deletedTasks);
    }

    public RetryFailedResult retryFailedTasks(long videoItemId) {
        List<Long> candidates = taskRepo.findRetryableFailedGroupIds(videoItemId);

        int retriedGroups = 0;
        int resetTasks = 0;
        for (Long gid : candidates) {
            try {
                RetryResult rr = retryGroup(gid);
                retriedGroups++;
                resetTasks += rr.reset().size();
            } catch (ApiException e) {
                if (e.getHttpStatus() >= 500) {
                    throw e;
                }
                // skip superseded or concurrently changed group
            }
        }
        return new RetryFailedResult(retriedGroups, resetTasks);
    }

    public VideoSnapshot readVideoSnapshot(long videoId) {
        VideoSnapshotRow v = videoRepo.findSnapshotRow(videoId)
                .orElseThrow(() -> new ApiException(404, ErrorCodes.NOT_FOUND));

        Optional<ResolvedModel> active = aiProviders.resolveVisualOptional(null);
        String visualState = aiProviders.resolveVisualState(
                v.visualStatus(), v.visualModel(), active.map(ResolvedModel::space).orElse(""), active.isPresent());

        List<TaskSnapshotRow> tRows = taskRepo.findLatestTaskSnapshotsForVideo(videoId);

        long maxGroupId = 0L;
        long maxFailedGroupId = 0L;
        Set<Long> failedGroupsSet = new LinkedHashSet<>();
        List<Long> taskIds = new ArrayList<>(tRows.size());
        for (TaskSnapshotRow r : tRows) {
            taskIds.add(r.id());
        }
        Map<Long, Progress> liveProgress = live.progressFor(taskIds);

        List<TaskSnapshot> taskSnapshots = new ArrayList<>(tRows.size());
        for (TaskSnapshotRow r : tRows) {
            if (r.groupId() > maxGroupId) {
                maxGroupId = r.groupId();
            }
            if (TaskConstants.STATUS_FAILED.equals(r.status())) {
                failedGroupsSet.add(r.groupId());
                if (r.groupId() > maxFailedGroupId) {
                    maxFailedGroupId = r.groupId();
                }
            }
            Progress p = liveProgress.get(r.id());
            taskSnapshots.add(new TaskSnapshot(
                    r.id(),
                    r.groupId(),
                    r.taskType(),
                    r.status(),
                    r.retryCount(),
                    r.errorMsg(),
                    p == null ? 0 : p.percent(),
                    p == null ? "" : p.text()));
        }

        List<Long> failedGroups = new ArrayList<>(failedGroupsSet);
        Collections.sort(failedGroups);
        boolean hasSubtitle =
                TaskConstants.TRACK_READY.equals(v.ccStatus()) || TaskConstants.TRACK_READY.equals(v.asrStatus());
        Map<String, Boolean> tracks = Map.of(
                "subtitle", hasSubtitle && v.normVersion() == SubtitleNorm.CURRENT_NORM_VERSION,
                "visual", TaskConstants.TRACK_READY.equals(v.visualStatus()) && !"OUTDATED".equals(visualState));

        return new VideoSnapshot(
                videoId,
                v.durationSec(),
                !v.videoKey().isEmpty(),
                presign(v.coverKey()),
                presign(v.spriteKey()),
                v.mediaStatus(),
                v.ccStatus(),
                v.asrStatus(),
                v.spriteStatus(),
                v.visualStatus(),
                visualState,
                v.visualModel(),
                v.summaryStatus(),
                v.normVersion(),
                tracks,
                taskSnapshots,
                maxGroupId,
                maxFailedGroupId,
                failedGroups.isEmpty() ? null : failedGroups);
    }

    /**
     * Streams SSE {@code snapshot} updates for one video on a JDK 21 Virtual Thread.
     */
    public void streamVideoEvents(long videoId, HttpServletResponse response) {
        try (Subscription sub = sseBus.subscribe(videoId)) {
            VideoSnapshot initial = readVideoSnapshot(videoId);
            prepareSseHeaders(response);
            PrintWriter writer = response.getWriter();
            writeSseEvent(writer, "snapshot", initial);

            while (!sseBus.isShuttingDown() && !Thread.currentThread().isInterrupted() && !writer.checkError()) {
                Boolean sig = sub.signals().poll(SSE_PING_MS, TimeUnit.MILLISECONDS);
                if (sseBus.isShuttingDown() || Boolean.FALSE.equals(sig)) {
                    break;
                }
                if (sig != null) {
                    try {
                        VideoSnapshot next = readVideoSnapshot(videoId);
                        writeSseEvent(writer, "snapshot", next);
                    } catch (ApiException e) {
                        if (e.getHttpStatus() == 404) {
                            return;
                        }
                    }
                } else {
                    writer.write(": ping\n\n");
                    writer.flush();
                }
            }
        } catch (ApiException e) {
            throw e;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        } catch (Exception ignored) {
            // client disconnected
        }
    }

    /**
     * Streams coalesced Task Center mutation signals ({@code ready} / {@code change})
     * with 150ms throttling and 15s {@code : ping} keep-alives.
     */
    public void streamTaskEvents(long videoId, HttpServletResponse response) {
        try (Subscription sub = sseBus.subscribe(videoId)) {
            prepareSseHeaders(response);
            PrintWriter writer = response.getWriter();
            writeSseEvent(writer, "ready", Map.of("ts", System.currentTimeMillis()));

            long cooldownNs = TimeUnit.MILLISECONDS.toNanos(TASK_EVENTS_COOLDOWN_MS);
            long pingNs = TimeUnit.MILLISECONDS.toNanos(SSE_PING_MS);
            long lastSentNs = System.nanoTime() - cooldownNs;
            boolean pending = false;
            long lastPingNs = System.nanoTime();

            while (!sseBus.isShuttingDown() && !Thread.currentThread().isInterrupted() && !writer.checkError()) {
                long nowNs = System.nanoTime();
                long waitMs = TimeUnit.NANOSECONDS.toMillis(Math.max(0L, pingNs - (nowNs - lastPingNs)));
                if (pending) {
                    long cooldownRemMs = TimeUnit.NANOSECONDS.toMillis(Math.max(0L, cooldownNs - (nowNs - lastSentNs)));
                    waitMs = Math.min(waitMs, Math.max(1L, cooldownRemMs));
                }
                Boolean sig = sub.signals().poll(Math.max(1L, waitMs), TimeUnit.MILLISECONDS);
                if (sseBus.isShuttingDown() || Boolean.FALSE.equals(sig)) {
                    break;
                }
                nowNs = System.nanoTime();
                if (sig != null) {
                    if (nowNs - lastSentNs >= cooldownNs) {
                        writeSseEvent(writer, "change", Map.of("ts", System.currentTimeMillis()));
                        lastSentNs = nowNs;
                        pending = false;
                        lastPingNs = nowNs;
                    } else {
                        pending = true;
                    }
                } else if (pending && nowNs - lastSentNs >= cooldownNs) {
                    writeSseEvent(writer, "change", Map.of("ts", System.currentTimeMillis()));
                    lastSentNs = nowNs;
                    pending = false;
                    lastPingNs = nowNs;
                } else if (nowNs - lastPingNs >= pingNs) {
                    writer.write(": ping\n\n");
                    writer.flush();
                    lastPingNs = nowNs;
                }
            }
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        } catch (Exception ignored) {
            // client disconnected
        }
    }

    private TaskSummaryCounts queryTaskSummary(long videoId) {
        TaskSummaryStatsRow s = taskRepo.querySummaryCounts(videoId);
        return new TaskSummaryCounts(s.processing(), s.retryable(), s.done(), s.terminal());
    }

    private static String aggregateStatus(
            long videoItemId, boolean hasVideo, List<TaskMemberView> members, Map<String, Long> currentHeads) {
        int active = 0;
        int failed = 0;
        int done = 0;
        int cancel = 0;
        for (TaskMemberView m : members) {
            switch (m.status()) {
                case TaskConstants.STATUS_FAILED -> failed++;
                case TaskConstants.STATUS_CANCELLED -> cancel++;
                case TaskConstants.STATUS_DONE -> done++;
                default -> active++;
            }
        }
        if (active > 0) {
            return "processing";
        }
        if (cancel > 0) {
            return "cancelled";
        }
        if (failed > 0) {
            if (!hasVideo) {
                return "failed";
            }
            for (TaskMemberView m : members) {
                if (TaskConstants.STATUS_FAILED.equals(m.status())
                        && Long.valueOf(m.id()).equals(currentHeads.get(videoItemId + ":" + m.type()))) {
                    return "failed_retryable";
                }
            }
            return "failed";
        }
        return done > 0 ? "done" : "cancelled";
    }

    private void prepareSseHeaders(HttpServletResponse response) {
        response.setStatus(HttpServletResponse.SC_OK);
        response.setContentType("text/event-stream;charset=UTF-8");
        response.setHeader("Cache-Control", "no-cache");
        response.setHeader("Connection", "keep-alive");
        response.setHeader("X-Accel-Buffering", "no");
    }

    private void writeSseEvent(PrintWriter writer, String event, Object payload) {
        try {
            String json = mapper.writeValueAsString(payload);
            writer.write("event: " + event + "\ndata: " + json + "\n\n");
            writer.flush();
        } catch (Exception ignored) {
            // ignore serialization failure
        }
    }

    private String presign(String key) {
        return (storage == null || key == null || key.isEmpty()) ? "" : storage.presignGet(key);
    }
}
