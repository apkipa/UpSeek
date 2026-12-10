package com.upseek.dal.repo;

import java.sql.Timestamp;
import java.time.Instant;
import java.time.LocalDateTime;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Collection;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.stream.Collectors;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Repository;

/**
 * Custom SQL data-access repository for {@code video_task} state transitions,
 * DAG slot checks, retention scans, and Task Center listings.
 * Keeps {@link JdbcTemplate} strictly inside {@code dal}.
 */
@Repository
public class TaskRepository {

    private static final String DISPATCH_GEN_MATCH_SQL =
            "COALESCE(JSON_VALUE(payload_json, '$.dispatch_gen' RETURNING SIGNED DEFAULT 0 ON EMPTY DEFAULT 0 ON ERROR), 0) IN (0, ?)";

    public record RetentionGroupStatRow(long groupId, Instant lastAt, long failedCount, long activeCount) {}

    public record TaskGroupMemberRow(
            long id,
            long videoItemId,
            String taskType,
            long groupId,
            String status,
            int retryCount,
            String errorMsg,
            String title,
            String creatorName,
            boolean hasVideo,
            Instant updatedAt) {}

    public record TaskSummaryStatsRow(int processing, int retryable, int done, int terminal) {}

    public record TaskSnapshotRow(
            long id, long groupId, String taskType, String status, int retryCount, String errorMsg) {}

    public record TaskMemberBriefRow(long id, String status, String payloadJson) {}

    private final JdbcTemplate jdbc;

    public TaskRepository(JdbcTemplate jdbc) {
        this.jdbc = jdbc;
    }

    public Optional<String> findLatestStatusByVideoAndTypeForUpdate(long videoId, String taskType) {
        List<String> statuses = jdbc.queryForList(
                "SELECT status FROM video_task WHERE video_item_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1 FOR UPDATE",
                String.class,
                videoId,
                taskType);
        return statuses.isEmpty() ? Optional.empty() : Optional.ofNullable(statuses.get(0));
    }

    public void assignGroupId(long groupId, List<Long> taskIds) {
        if (taskIds == null || taskIds.isEmpty()) {
            return;
        }
        String ph = placeholders(taskIds.size());
        List<Object> args = new ArrayList<>(taskIds.size() + 1);
        args.add(groupId);
        args.addAll(taskIds);
        jdbc.update("UPDATE video_task SET group_id = ? WHERE id IN (" + ph + ")", args.toArray());
    }

    public int countActiveByVideoId(long videoId) {
        Integer active = jdbc.queryForObject(
                "SELECT COUNT(*) FROM video_task WHERE video_item_id = ? AND status IN ('WAITING','PENDING','RUNNING')",
                Integer.class,
                videoId);
        return active == null ? 0 : active;
    }

    public Map<Long, List<Long>> findGroupTaskIdsByVideoId(long videoId) {
        Map<Long, List<Long>> groupTasks = new HashMap<>();
        jdbc.query(
                "SELECT group_id, id FROM video_task WHERE video_item_id = ?",
                rs -> {
                    groupTasks.computeIfAbsent(rs.getLong(1), k -> new ArrayList<>()).add(rs.getLong(2));
                },
                videoId);
        return groupTasks;
    }

    public void deleteByVideoId(long videoId) {
        jdbc.update("DELETE FROM video_task WHERE video_item_id = ?", videoId);
    }

    public Optional<String> findLatestPayloadByVideoAndType(long videoId, String taskType) {
        List<String> payloads = jdbc.queryForList(
                "SELECT payload_json FROM video_task WHERE video_item_id = ? AND task_type = ? AND payload_json IS NOT NULL ORDER BY id DESC LIMIT 1",
                String.class,
                videoId,
                taskType);
        return payloads.isEmpty() ? Optional.empty() : Optional.ofNullable(payloads.get(0));
    }

    public List<RetentionGroupStatRow> findRetentionGroupStats() {
        List<Map<String, Object>> rows = jdbc.queryForList(
                """
                SELECT group_id, MAX(updated_at) AS last_at,
                       SUM(status = 'FAILED') AS failed,
                       SUM(status IN ('WAITING','PENDING','RUNNING')) AS active
                  FROM video_task
                 GROUP BY group_id
                """);
        List<RetentionGroupStatRow> out = new ArrayList<>(rows.size());
        for (Map<String, Object> r : rows) {
            out.add(new RetentionGroupStatRow(
                    asLong(r.get("group_id")),
                    toInstant(r.get("last_at")),
                    asLong(r.get("failed")),
                    asLong(r.get("active"))));
        }
        return out;
    }

    public Optional<Long> findVideoIdByGroupId(long groupId) {
        List<Long> vids = jdbc.queryForList(
                "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", Long.class, groupId);
        return vids.isEmpty() ? Optional.empty() : Optional.ofNullable(vids.get(0));
    }

    public void deleteByGroupId(long groupId) {
        jdbc.update("DELETE FROM video_task WHERE group_id = ?", groupId);
    }

    public int countDistinctGroups(long videoId) {
        Integer totalObj = jdbc.queryForObject(
                "SELECT COUNT(DISTINCT t.group_id) FROM video_task t WHERE (? = 0 OR t.video_item_id = ?)",
                Integer.class,
                videoId,
                videoId);
        return totalObj == null ? 0 : totalObj;
    }

    public List<Long> listGroupIdsPage(long videoId, int limit, int offset) {
        return jdbc.queryForList(
                "SELECT t.group_id FROM video_task t WHERE (? = 0 OR t.video_item_id = ?) "
                        + "GROUP BY t.group_id ORDER BY t.group_id DESC LIMIT ? OFFSET ?",
                Long.class,
                videoId,
                videoId,
                limit,
                offset);
    }

    public List<TaskGroupMemberRow> listGroupMembersWithMeta(List<Long> groupIds) {
        if (groupIds == null || groupIds.isEmpty()) {
            return List.of();
        }
        String ph = placeholders(groupIds.size());
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT t.id, t.video_item_id, t.task_type, t.group_id, t.status, t.retry_count, t.error_msg, "
                        + "COALESCE(v.title, '') AS title, COALESCE(c.name, '') AS creator_name, "
                        + "(v.id IS NOT NULL) AS has_video, t.updated_at "
                        + "FROM video_task t LEFT JOIN video_item v ON v.id = t.video_item_id "
                        + "LEFT JOIN creator c ON c.id = v.creator_id "
                        + "WHERE t.group_id IN ("
                        + ph
                        + ") ORDER BY t.group_id DESC, t.id ASC",
                groupIds.toArray());
        List<TaskGroupMemberRow> out = new ArrayList<>(rows.size());
        for (Map<String, Object> r : rows) {
            out.add(new TaskGroupMemberRow(
                    ((Number) r.get("id")).longValue(),
                    ((Number) r.get("video_item_id")).longValue(),
                    asStr(r.get("task_type")),
                    ((Number) r.get("group_id")).longValue(),
                    asStr(r.get("status")),
                    ((Number) r.get("retry_count")).intValue(),
                    r.get("error_msg") == null ? null : r.get("error_msg").toString(),
                    asStr(r.get("title")),
                    asStr(r.get("creator_name")),
                    ((Number) r.get("has_video")).intValue() != 0,
                    toInstant(r.get("updated_at"))));
        }
        return out;
    }

    public Map<String, Long> findCurrentSlotHeads(Collection<Long> videoIds) {
        Map<String, Long> heads = new HashMap<>();
        if (videoIds == null || videoIds.isEmpty()) {
            return heads;
        }
        String vph = placeholders(videoIds.size());
        jdbc.query(
                "SELECT video_item_id, task_type, MAX(id) FROM video_task WHERE video_item_id IN ("
                        + vph
                        + ") GROUP BY video_item_id, task_type",
                rs -> {
                    heads.put(rs.getLong(1) + ":" + rs.getString(2), rs.getLong(3));
                },
                videoIds.toArray());
        return heads;
    }

    public TaskSummaryStatsRow querySummaryCounts(long videoId) {
        int[] counts = new int[4]; // processing, retryable, done, terminal
        jdbc.query(
                """
                SELECT
                    SUM(t.status IN ('WAITING','PENDING','RUNNING')) AS active_cnt,
                    SUM(t.status = 'FAILED') AS failed_cnt,
                    SUM(t.status = 'CANCELLED') AS cancel_cnt,
                    SUM(t.status = 'DONE') AS done_cnt,
                    SUM(CASE WHEN t.status = 'FAILED' AND t.id = h.max_id AND v.id IS NOT NULL THEN 1 ELSE 0 END) AS retryable_failed
                FROM video_task t
                LEFT JOIN video_item v ON v.id = t.video_item_id
                JOIN (
                    SELECT video_item_id, task_type, MAX(id) AS max_id
                    FROM video_task
                    WHERE (? = 0 OR video_item_id = ?)
                    GROUP BY video_item_id, task_type
                ) h ON h.video_item_id = t.video_item_id AND h.task_type = t.task_type
                WHERE (? = 0 OR t.video_item_id = ?)
                GROUP BY t.group_id
                """,
                rs -> {
                    long active = rs.getLong(1);
                    long failed = rs.getLong(2);
                    long cancel = rs.getLong(3);
                    long done = rs.getLong(4);
                    long retryableFailed = rs.getLong(5);
                    if (active > 0) {
                        counts[0]++;
                        return;
                    }
                    counts[3]++;
                    if (failed == 0 && cancel == 0 && done > 0) {
                        counts[2]++;
                    }
                    if (cancel == 0 && retryableFailed > 0) {
                        counts[1]++;
                    }
                },
                videoId,
                videoId,
                videoId,
                videoId);
        return new TaskSummaryStatsRow(counts[0], counts[1], counts[2], counts[3]);
    }

    public Optional<Long> findMaxTaskIdByVideoAndType(long videoId, String taskType) {
        Long head = jdbc.queryForObject(
                "SELECT MAX(id) FROM video_task WHERE video_item_id = ? AND task_type = ?",
                Long.class,
                videoId,
                taskType);
        return Optional.ofNullable(head);
    }

    public Optional<String> findLatestMemberStatus(long groupId, String taskType) {
        List<String> list = jdbc.queryForList(
                "SELECT status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
                String.class,
                groupId,
                taskType);
        return list.isEmpty() ? Optional.empty() : Optional.ofNullable(list.get(0));
    }

    public Optional<TaskMemberBriefRow> findLatestMemberBrief(long groupId, String taskType) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT id, status, payload_json FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
                groupId,
                taskType);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> r = rows.get(0);
        return Optional.of(new TaskMemberBriefRow(
                ((Number) r.get("id")).longValue(),
                asStr(r.get("status")),
                r.get("payload_json") == null ? "" : r.get("payload_json").toString()));
    }

    public void resetTaskForRetry(long taskId, String status, String payloadJson) {
        jdbc.update(
                "UPDATE video_task SET status = ?, payload_json = ?, error_msg = NULL, retry_count = 0, updated_at = NOW(3) WHERE id = ?",
                status,
                payloadJson,
                taskId);
    }

    public int cancelNonTerminalInGroup(long groupId) {
        return jdbc.update(
                "UPDATE video_task SET status = 'CANCELLED', updated_at = NOW(3) WHERE group_id = ? AND status IN ('WAITING', 'PENDING', 'RUNNING')",
                groupId);
    }

    public List<Long> findCleanupCandidateGroupIds(boolean onlyDone, long videoItemId) {
        String having = onlyDone
                ? " HAVING SUM(status IN ('WAITING','PENDING','RUNNING')) = 0 AND SUM(status <> 'DONE') = 0"
                : " HAVING SUM(status IN ('WAITING','PENDING','RUNNING')) = 0";
        return jdbc.queryForList(
                "SELECT group_id FROM video_task WHERE (? = 0 OR video_item_id = ?) GROUP BY group_id"
                        + having
                        + " ORDER BY group_id ASC",
                Long.class,
                videoItemId,
                videoItemId);
    }

    public List<Long> findRetryableFailedGroupIds(long videoItemId) {
        return jdbc.queryForList(
                """
                SELECT group_id FROM video_task
                WHERE (? = 0 OR video_item_id = ?)
                GROUP BY group_id
                HAVING SUM(status IN ('WAITING','PENDING','RUNNING')) = 0
                   AND SUM(status = 'CANCELLED') = 0
                   AND SUM(status = 'FAILED') > 0
                ORDER BY group_id ASC
                """,
                Long.class,
                videoItemId,
                videoItemId);
    }

    public List<TaskSnapshotRow> findLatestTaskSnapshotsForVideo(long videoId) {
        List<Map<String, Object>> tRows = jdbc.queryForList(
                """
                SELECT t.id, t.group_id, t.task_type, t.status, t.retry_count, t.error_msg
                  FROM video_task t
                  JOIN (SELECT task_type, MAX(id) AS max_id FROM video_task WHERE video_item_id = ? GROUP BY task_type) m
                    ON m.max_id = t.id
                """,
                videoId);
        List<TaskSnapshotRow> out = new ArrayList<>(tRows.size());
        for (Map<String, Object> r : tRows) {
            out.add(new TaskSnapshotRow(
                    ((Number) r.get("id")).longValue(),
                    ((Number) r.get("group_id")).longValue(),
                    asStr(r.get("task_type")),
                    asStr(r.get("status")),
                    ((Number) r.get("retry_count")).intValue(),
                    r.get("error_msg") == null ? null : r.get("error_msg").toString()));
        }
        return out;
    }

    public int markEventStart(long taskId, long dispatchGen) {
        return jdbc.update(
                "UPDATE video_task SET status = 'RUNNING', updated_at = NOW(3) WHERE id = ? AND status IN ('PENDING', 'RUNNING') AND "
                        + DISPATCH_GEN_MATCH_SQL,
                taskId,
                dispatchGen);
    }

    public int touchEventRunning(long taskId, long dispatchGen) {
        return jdbc.update(
                "UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = 'RUNNING' AND "
                        + DISPATCH_GEN_MATCH_SQL,
                taskId,
                dispatchGen);
    }

    public int markEventRetry(long taskId, long dispatchGen, int attempt, String errorMsg) {
        return jdbc.update(
                "UPDATE video_task SET status = 'RUNNING', retry_count = ?, error_msg = ?, updated_at = NOW(3) "
                        + "WHERE id = ? AND status IN ('PENDING', 'RUNNING') AND "
                        + DISPATCH_GEN_MATCH_SQL,
                attempt,
                errorMsg,
                taskId,
                dispatchGen);
    }

    public void markTaskDone(long taskId) {
        jdbc.update("UPDATE video_task SET status = 'DONE', error_msg = NULL, updated_at = NOW(3) WHERE id = ?", taskId);
    }

    public void markTaskFailed(long taskId, String errorMsg) {
        jdbc.update(
                "UPDATE video_task SET status = 'FAILED', error_msg = ?, updated_at = NOW(3) WHERE id = ?",
                errorMsg,
                taskId);
    }

    public void markTaskPending(long taskId) {
        jdbc.update("UPDATE video_task SET status = 'PENDING', updated_at = NOW(3) WHERE id = ?", taskId);
    }

    public void updatePendingPayload(long taskId, String payloadJson) {
        jdbc.update(
                "UPDATE video_task SET payload_json = ? WHERE id = ? AND status = 'PENDING'", payloadJson, taskId);
    }

    public List<Long> findPendingIdsByGroupId(long groupId) {
        return jdbc.queryForList(
                "SELECT id FROM video_task WHERE group_id = ? AND status = 'PENDING' ORDER BY id ASC",
                Long.class,
                groupId);
    }

    public List<Long> findStaleRunningIds() {
        return jdbc.queryForList(
                "SELECT id FROM video_task WHERE status = 'RUNNING' AND updated_at < NOW() - INTERVAL 24 HOUR",
                Long.class);
    }

    public List<Long> findAllPendingIds() {
        return jdbc.queryForList(
                "SELECT id FROM video_task WHERE status = 'PENDING' ORDER BY id ASC", Long.class);
    }

    private static String placeholders(int n) {
        return java.util.stream.IntStream.range(0, n).mapToObj(i -> "?").collect(Collectors.joining(","));
    }

    private static String asStr(Object o) {
        return o == null ? "" : o.toString();
    }

    private static long asLong(Object o) {
        return o instanceof Number n ? n.longValue() : 0L;
    }

    private static Instant toInstant(Object o) {
        if (o instanceof Timestamp ts) {
            return ts.toInstant();
        }
        if (o instanceof LocalDateTime ldt) {
            return ldt.toInstant(ZoneOffset.UTC);
        }
        return null;
    }
}
