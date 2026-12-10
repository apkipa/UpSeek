package com.upseek.dal.repo;

import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Repository;

/**
 * Lease-based object GC queue repository implementing DESIGN_v2 §3.1 invariants:
 * <ul>
 *   <li>Only {@link #stage} (at fresh allocation) and {@link #retire} (at verified replacement/delete) INSERT.</li>
 *   <li>{@link #extendStaged} and {@link #expediteAfter} are strictly UPDATE-only so slow requests
 *       or duplicate MQ deliveries can never resurrect an already-disarmed live key.</li>
 *   <li>{@link #disarm} returns affected row count so callers detect GC races ({@code ErrNotStaged}).</li>
 * </ul>
 * Generic MyBatis-Plus {@code BaseMapper} CRUD is intentionally omitted for {@code obj_gc_queue}
 * so callers cannot bypass these invariants.
 */
@Repository
public class ObjGcQueueRepository {

    public record LockedTarget(String target, boolean isPrefix, Instant reviewAfter) {}

    private final JdbcTemplate jdbc;

    public ObjGcQueueRepository(JdbcTemplate jdbc) {
        this.jdbc = jdbc;
    }

    public int stage(String target, long delayMicros) {
        return jdbc.update(
                """
                INSERT INTO obj_gc_queue (target, is_prefix, review_after)
                VALUES (?, 0, TIMESTAMPADD(MICROSECOND, ?, NOW(3)))
                ON DUPLICATE KEY UPDATE
                    review_after = GREATEST(review_after, VALUES(review_after))
                """,
                target,
                delayMicros);
    }

    public int extendStaged(String target, long delayMicros) {
        return jdbc.update(
                """
                UPDATE obj_gc_queue
                SET review_after = GREATEST(review_after, TIMESTAMPADD(MICROSECOND, ?, NOW(3)))
                WHERE target = ? AND is_prefix = 0
                """,
                delayMicros,
                target);
    }

    public int disarm(String target) {
        return jdbc.update(
                """
                DELETE FROM obj_gc_queue
                WHERE target = ? AND is_prefix = 0
                """,
                target);
    }

    public int expediteAfter(String target, long delayMicros) {
        return jdbc.update(
                """
                UPDATE obj_gc_queue
                SET review_after = LEAST(review_after, TIMESTAMPADD(MICROSECOND, ?, NOW(3)))
                WHERE target = ? AND is_prefix = 0
                """,
                delayMicros,
                target);
    }

    public int retire(String target, int isPrefix, long delayMicros) {
        return jdbc.update(
                """
                INSERT INTO obj_gc_queue (target, is_prefix, review_after)
                VALUES (?, ?, TIMESTAMPADD(MICROSECOND, ?, NOW(3)))
                ON DUPLICATE KEY UPDATE
                    is_prefix = GREATEST(is_prefix, VALUES(is_prefix)),
                    review_after = LEAST(review_after, VALUES(review_after))
                """,
                target,
                isPrefix,
                delayMicros);
    }

    public List<String> selectDueTargets(int limit) {
        return jdbc.queryForList(
                """
                SELECT target
                FROM obj_gc_queue
                WHERE review_after <= NOW(3)
                ORDER BY review_after ASC, target ASC
                LIMIT ?
                """,
                String.class,
                limit);
    }

    public Optional<LockedTarget> lockDueTargetSkipLocked(String target) {
        List<LockedTarget> rows = jdbc.query(
                """
                SELECT target, is_prefix, review_after
                FROM obj_gc_queue
                WHERE target = ? AND review_after <= NOW(3)
                FOR UPDATE SKIP LOCKED
                """,
                (rs, rowNum) -> {
                    Timestamp ts = rs.getTimestamp(3);
                    return new LockedTarget(
                            rs.getString(1),
                            rs.getBoolean(2),
                            ts == null ? null : ts.toInstant());
                },
                target);
        return rows.isEmpty() ? Optional.empty() : Optional.of(rows.get(0));
    }

    public int deferTarget(String target, long delayMicros) {
        return jdbc.update(
                """
                UPDATE obj_gc_queue
                SET review_after = GREATEST(review_after, TIMESTAMPADD(MICROSECOND, ?, NOW(3)))
                WHERE target = ?
                """,
                delayMicros,
                target);
    }

    public int deleteTarget(String target) {
        return jdbc.update("DELETE FROM obj_gc_queue WHERE target = ?", target);
    }
}
