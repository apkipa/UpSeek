package com.upseek.storage;

import com.upseek.dal.repo.ObjGcQueueRepository;
import java.time.Duration;
import java.util.Collection;
import java.util.List;
import java.util.TreeSet;
import org.springframework.stereotype.Service;

/**
 * Lease-based object GC queue service implementing DESIGN_v2 §3.1 invariants:
 * - {@link #stage} inserts a 48h lease at fresh object key allocation (strictly > 24h RecoverStale).
 * - {@link #extendStaged}, {@link #expedite}, and {@link #expediteAfter} are UPDATE-only
 *   so delayed retries or duplicate MQ deliveries can never resurrect a committed live key.
 * - {@link #disarmStaged} asserts {@code affected > 0} (throws {@link NotStagedException}
 *   if {@link ObjGcSweeper} already reaped the object).
 * - Multi-key operations lock keys in canonical sorted order to eliminate InnoDB deadlocks.
 */
@Service
public class ObjGcService {

    public static final Duration STAGE_GRACE = Duration.ofHours(48);
    public static final Duration RETIRE_GRACE = Duration.ofMinutes(5);
    public static final Duration CANCEL_GRACE = Duration.ofHours(1);

    private final ObjGcQueueRepository repo;

    public ObjGcService(ObjGcQueueRepository repo) {
        this.repo = repo;
    }

    public void stage(Duration delay, String... keys) {
        stage(delay, List.of(keys));
    }

    public void stage(Duration delay, Collection<String> keys) {
        long micros = toMicros(delay);
        for (String k : uniqueSorted(keys)) {
            repo.stage(k, micros);
        }
    }

    public void extendStaged(Duration delay, String... keys) {
        long micros = toMicros(delay);
        for (String k : uniqueSorted(List.of(keys))) {
            repo.extendStaged(k, micros);
        }
    }

    public void disarm(String... keys) {
        for (String k : uniqueSorted(List.of(keys))) {
            repo.disarm(k);
        }
    }

    public void disarmStaged(String... keys) {
        disarmStaged(List.of(keys));
    }

    public void disarmStaged(Collection<String> keys) {
        for (String k : uniqueSorted(keys)) {
            int n = repo.disarm(k);
            if (n <= 0) {
                throw new NotStagedException(k);
            }
        }
    }

    public void expedite(String... keys) {
        expediteAfter(Duration.ZERO, List.of(keys));
    }

    public void expedite(Collection<String> keys) {
        expediteAfter(Duration.ZERO, keys);
    }

    public void expediteAfter(Duration delay, String... keys) {
        expediteAfter(delay, List.of(keys));
    }

    public void expediteAfter(Duration delay, Collection<String> keys) {
        long micros = toMicros(delay);
        for (String k : uniqueSorted(keys)) {
            repo.expediteAfter(k, micros);
        }
    }

    public void retire(Duration grace, String... keys) {
        long micros = toMicros(grace);
        for (String k : uniqueSorted(List.of(keys))) {
            repo.retire(k, 0, micros);
        }
    }

    public void retireReplaced(Duration grace, String oldKey, String newKey) {
        String o = oldKey == null ? "" : oldKey.trim();
        String n = newKey == null ? "" : newKey.trim();
        if (o.isEmpty() || o.equals(n)) {
            return;
        }
        repo.retire(o, 0, toMicros(grace));
    }

    public void retirePrefix(Duration grace, String... prefixes) {
        long micros = toMicros(grace);
        for (String p : uniqueSorted(List.of(prefixes))) {
            String normalized = p.endsWith("/") ? p : p + "/";
            repo.retire(normalized, 1, micros);
        }
    }

    static List<String> uniqueSorted(Collection<String> keys) {
        if (keys == null || keys.isEmpty()) {
            return List.of();
        }
        TreeSet<String> sorted = new TreeSet<>();
        for (String k : keys) {
            if (k != null) {
                String trimmed = k.trim();
                if (!trimmed.isEmpty()) {
                    sorted.add(trimmed);
                }
            }
        }
        return List.copyOf(sorted);
    }

    static long toMicros(Duration d) {
        if (d == null || d.isNegative()) {
            return 0L;
        }
        return d.toSeconds() * 1_000_000L + (d.toNanosPart() / 1_000L);
    }
}
