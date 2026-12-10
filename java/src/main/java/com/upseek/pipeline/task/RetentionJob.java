package com.upseek.pipeline.task;

import com.upseek.dal.entity.VideoTaskEntity;
import com.upseek.dal.mapper.VideoTaskMapper;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.TaskRepository.RetentionGroupStatRow;
import com.upseek.system.config.SysConfigService;
import java.time.Instant;
import java.time.temporal.ChronoUnit;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Optional;
import java.util.Set;
import net.javacrumbs.shedlock.spring.annotation.SchedulerLock;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Periodic terminal task-group retention sweeper (DESIGN_v2 §3.1 ⑧),
 * following strict {@code video_item -> video_task} lock ordering and
 * guarded by ShedLock across multi-instance Master nodes.
 */
@Component
public class RetentionJob {

    public static final int DEFAULT_DONE_DAYS = 30;
    public static final int DEFAULT_FAILED_DAYS = 90;
    private static final Logger log = LoggerFactory.getLogger(RetentionJob.class);

    private final TaskRepository taskRepo;
    private final VideoTaskMapper taskMapper;
    private final TaskDag taskDag;
    private final TransactionTemplate txTemplate;
    private final SysConfigService sysConfig;
    private final TaskLiveStore live;
    private final SseEventBus sseBus;

    public RetentionJob(
            TaskRepository taskRepo,
            VideoTaskMapper taskMapper,
            TaskDag taskDag,
            TransactionTemplate txTemplate,
            SysConfigService sysConfig,
            TaskLiveStore live,
            SseEventBus sseBus) {
        this.taskRepo = taskRepo;
        this.taskMapper = taskMapper;
        this.taskDag = taskDag;
        this.txTemplate = txTemplate;
        this.sysConfig = sysConfig;
        this.live = live;
        this.sseBus = sseBus;
    }

    @Scheduled(fixedDelayString = "PT1H", initialDelayString = "PT1M")
    @SchedulerLock(name = "upseek_task_retention", lockAtMostFor = "PT15M", lockAtLeastFor = "PT30S")
    public void sweep() {
        int doneDays = sysConfig.getInt("task.retention", "done_days", DEFAULT_DONE_DAYS);
        int failedDays = sysConfig.getInt("task.retention", "failed_days", DEFAULT_FAILED_DAYS);
        try {
            int removed = cleanup(doneDays, failedDays);
            if (removed > 0) {
                log.info("retention removed expired task groups count={}", removed);
            }
        } catch (Exception e) {
            log.error("retention sweep error: {}", e.getMessage());
        }
    }

    public int cleanup(int doneDays, int failedDays) {
        List<RetentionGroupStatRow> rows = taskRepo.findRetentionGroupStats();
        Instant now = Instant.now();
        record Candidate(long groupId, boolean hasFailed) {}
        List<Candidate> stale = new ArrayList<>();
        for (RetentionGroupStatRow r : rows) {
            if (r.lastAt() == null || r.activeCount() > 0) {
                continue;
            }
            int days = r.failedCount() > 0 ? failedDays : doneDays;
            if (days <= 0 || r.lastAt().isBefore(now.minus(days, ChronoUnit.DAYS))) {
                stale.add(new Candidate(r.groupId(), r.failedCount() > 0));
            }
        }

        int removed = 0;
        Set<Long> touchedVideos = new LinkedHashSet<>();
        for (Candidate c : stale) {
            record DelRes(boolean ok, long videoId, List<Long> taskIds) {}
            DelRes dr = txTemplate.execute(tx -> {
                Optional<Long> optVid = taskRepo.findVideoIdByGroupId(c.groupId());
                if (optVid.isEmpty()) {
                    return new DelRes(false, 0L, List.of());
                }
                long vid = optVid.get();
                taskDag.lockVideoIfPresent(vid);
                List<VideoTaskEntity> members = taskMapper.selectGroupForUpdate(c.groupId());
                if (members.isEmpty()) {
                    return new DelRes(false, 0L, List.of());
                }
                Instant latest = null;
                boolean hasFailed = false;
                List<Long> ids = new ArrayList<>(members.size());
                for (VideoTaskEntity m : members) {
                    if (!TaskConstants.isTerminal(m.getStatus())) {
                        return new DelRes(false, 0L, List.of());
                    }
                    if (TaskConstants.STATUS_FAILED.equals(m.getStatus())) {
                        hasFailed = true;
                    }
                    if (m.getUpdatedAt() != null && (latest == null || m.getUpdatedAt().isAfter(latest))) {
                        latest = m.getUpdatedAt();
                    }
                    ids.add(m.getId());
                }
                Instant cutoff = cutoffFor(now, hasFailed ? failedDays : doneDays);
                if (latest == null || !latest.isBefore(cutoff)) {
                    return new DelRes(false, 0L, List.of());
                }
                taskRepo.deleteByGroupId(c.groupId());
                return new DelRes(true, vid, ids);
            });
            if (dr != null && dr.ok()) {
                removed++;
                live.deleteGroup(c.groupId(), dr.taskIds());
                if (dr.videoId() > 0) {
                    touchedVideos.add(dr.videoId());
                }
            }
        }
        if (removed > 0) {
            if (!touchedVideos.isEmpty()) {
                touchedVideos.forEach(sseBus::publish);
            } else {
                sseBus.publish(0L);
            }
        }
        return removed;
    }

    private static Instant cutoffFor(Instant now, int days) {
        return days <= 0 ? now : now.minus(days, ChronoUnit.DAYS);
    }
}
