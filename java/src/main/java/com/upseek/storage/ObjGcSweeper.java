package com.upseek.storage;

import com.upseek.dal.repo.ObjGcQueueRepository;
import com.upseek.dal.repo.ObjGcQueueRepository.LockedTarget;
import java.time.Duration;
import java.util.List;
import java.util.Optional;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Online asynchronous S3 GC sweeper. Multi-instance safe via per-target
 * {@code FOR UPDATE SKIP LOCKED}; a single failing target is deferred by +5m
 * so it never head-of-line blocks remaining entries.
 */
@Component
public class ObjGcSweeper {

    private static final Logger log = LoggerFactory.getLogger(ObjGcSweeper.class);
    static final Duration SWEEP_ERROR_BACKOFF = Duration.ofMinutes(5);
    static final int DEFAULT_BATCH_SIZE = 100;

    private final ObjGcQueueRepository repo;
    private final S3StorageService storage;
    private final TransactionTemplate txTemplate;

    public ObjGcSweeper(ObjGcQueueRepository repo, S3StorageService storage, TransactionTemplate txTemplate) {
        this.repo = repo;
        this.storage = storage;
        this.txTemplate = txTemplate;
    }

    @Scheduled(fixedDelay = 60_000L, initialDelay = 30_000L)
    public void scheduledSweep() {
        try {
            int deleted = sweepOnce(DEFAULT_BATCH_SIZE);
            if (deleted > 0) {
                log.info("object gc swept deleted={}", deleted);
            }
        } catch (Exception e) {
            log.error("object gc sweep loop failed", e);
        }
    }

    public int sweepOnce(int batchSize) {
        int limit = batchSize <= 0 ? DEFAULT_BATCH_SIZE : batchSize;
        List<String> targets = repo.selectDueTargets(limit);
        if (targets == null || targets.isEmpty()) {
            return 0;
        }
        int deleted = 0;
        for (String target : targets) {
            if (target == null || target.isBlank()) {
                continue;
            }
            try {
                Boolean ok = txTemplate.execute(status -> reapOneLocked(target));
                if (Boolean.TRUE.equals(ok)) {
                    deleted++;
                }
            } catch (Exception e) {
                log.warn("object gc reap target failed, deferring target={} err={}", target, e.getMessage());
                try {
                    repo.deferTarget(target, ObjGcService.toMicros(SWEEP_ERROR_BACKOFF));
                } catch (Exception derr) {
                    log.warn("object gc defer failed target={} err={}", target, derr.getMessage());
                }
            }
        }
        return deleted;
    }

    private boolean reapOneLocked(String target) {
        Optional<LockedTarget> optRow = repo.lockDueTargetSkipLocked(target);
        if (optRow.isEmpty()) {
            return false;
        }
        boolean isPrefix = optRow.get().isPrefix();
        try {
            storage.abortMultipartUploads(target, isPrefix);
        } catch (Exception ignored) {
            // best effort abort before delete
        }
        if (isPrefix) {
            storage.deletePrefixInternal(target);
        } else {
            storage.deleteObjectInternal(target);
        }
        repo.deleteTarget(target);
        return true;
    }
}
