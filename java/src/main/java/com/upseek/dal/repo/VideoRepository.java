package com.upseek.dal.repo;

import java.sql.Timestamp;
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
 * Custom SQL data-access repository for {@code video_item} catalog listings,
 * search hydration, ES sync projections, and pipeline fact updates.
 * Keeps {@link JdbcTemplate} strictly inside {@code dal}.
 */
@Repository
public class VideoRepository {

    private static final String LATEST_TASK_STATUS_EXPR =
            """
            COALESCE((SELECT t.status FROM video_task t
              WHERE t.video_item_id = v.id
                AND t.id = (SELECT MAX(t2.id) FROM video_task t2
                            WHERE t2.video_item_id = t.video_item_id AND t2.task_type = t.task_type)
              ORDER BY FIELD(t.status, 'RUNNING', 'PENDING', 'WAITING', 'FAILED', 'CANCELLED', 'DONE'), t.id DESC
              LIMIT 1), '')""";

    private static final String VIDEO_COLUMNS =
            "v.id, v.creator_id, COALESCE(c.name, '') AS creator_name, COALESCE(c.platform, 'other') AS platform, "
                    + "COALESCE(c.space_url, '') AS creator_space_url, v.ingest_mode, "
                    + "v.title, v.part_title, v.description, v.duration_sec, v.pub_time, "
                    + "v.cover_key, v.sprite_key, (v.video_key <> '') AS has_video, v.source_url, "
                    + "v.media_status, v.cc_status, v.asr_status, v.sprite_status, v.visual_status, v.summary_status, "
                    + "v.norm_version, v.visual_model, v.created_at, v.updated_at, "
                    + LATEST_TASK_STATUS_EXPR
                    + " AS task_status";

    public record VideoFilterCriteria(
            long creatorId,
            List<Long> recalledIds,
            String platform,
            long fromUnix,
            long toUnix,
            String statusFilter) {}

    public record SearchFilterCriteria(Long creatorId, String platform, Long fromUnix, Long toUnix) {}

    public record VideoCatalogRow(
            long id,
            long creatorId,
            String creatorName,
            String platform,
            String creatorSpaceUrl,
            String ingestMode,
            String title,
            String partTitle,
            String description,
            String tagsJson,
            int durationSec,
            String pubTime,
            String coverKey,
            String spriteKey,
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
            String taskStatus,
            String createdAt,
            String updatedAt) {}

    public record MetaScoringRow(long id, String title, String partTitle, String tagsJson, String sourceUrl) {}

    public record ExistingVideoHashRow(long id, String title, long creatorId, String creatorName) {}

    public record ArchivedVideoRow(long id, String sourceKey, String sourceUrl) {}

    public record DeleteVideoRow(String videoKey, String visualModel) {}

    public record RedoVideoRow(
            String sourceUrl,
            String ingestMode,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String spriteStatus,
            String videoKey,
            String platform) {}

    public record SubtitleStatusRow(String asrStatus, String ccStatus, String spriteStatus) {}

    public record SummaryMetaRow(
            String summaryStatus,
            String summaryKey,
            String asrKey,
            String ccKey,
            String spriteKey,
            String platform,
            String sourceUrl) {}

    public record VideoSnapshotRow(
            long id,
            int durationSec,
            String videoKey,
            String coverKey,
            String spriteKey,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String spriteStatus,
            String visualStatus,
            String visualModel,
            String summaryStatus,
            int normVersion) {}

    public record EsMetaSyncRow(
            long id,
            String title,
            String partTitle,
            String sourceUrl,
            String tagsJson,
            long creatorId,
            String platform,
            long pubTs) {}

    public record EsSubtitleSyncRow(
            long creatorId,
            String platform,
            long pubTs,
            String ccStatus,
            String ccKey,
            String asrStatus,
            String asrKey) {}

    public record AllVideoRow(
            long id,
            long creatorId,
            String creatorName,
            String platform,
            String ingestMode,
            String title,
            String partTitle,
            String coverKey,
            int durationSec,
            String pubTime,
            String sourceUrl,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String visualStatus,
            String summaryStatus,
            int normVersion,
            String visualModel,
            String taskStatus) {}

    public record SearchVideoRow(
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

    public record WorkVideoContextRow(
            long creatorId,
            String sourceUrl,
            String title,
            String partTitle,
            String description,
            int durationSec,
            long pubTs,
            String tagsJson,
            String videoKey,
            String audioKey,
            String coverKey,
            String ccKey,
            String asrKey,
            String spriteKey,
            String platform,
            String creatorName) {}

    public record MediaFactsRow(
            long creatorId,
            String videoKey,
            String audioKey,
            String coverKey,
            String ccKey,
            int durationSec) {}

    public record VisualContextRow(long creatorId, long pubTs, String visualModel, String platform) {}

    private record BuiltWhere(String sql, List<Object> args) {}

    private final JdbcTemplate jdbc;

    public VideoRepository(JdbcTemplate jdbc) {
        this.jdbc = jdbc;
    }

    public long countAll() {
        Long n = jdbc.queryForObject("SELECT COUNT(*) FROM video_item", Long.class);
        return n == null ? 0L : n;
    }

    public Map<Long, Integer> countByCreatorIds(Collection<Long> creatorIds) {
        Map<Long, Integer> counts = new HashMap<>();
        if (creatorIds == null || creatorIds.isEmpty()) {
            return counts;
        }
        String ph = placeholders(creatorIds.size());
        jdbc.query(
                "SELECT creator_id, COUNT(*) FROM video_item WHERE creator_id IN (" + ph + ") GROUP BY creator_id",
                rs -> {
                    counts.put(rs.getLong(1), rs.getInt(2));
                },
                creatorIds.toArray());
        return counts;
    }

    public Optional<Long> findDuplicateBySourceKey(String sourceKey, long creatorId) {
        List<Long> dups = jdbc.queryForList(
                "SELECT id FROM video_item WHERE source_key = ? AND creator_id = ? ORDER BY id DESC LIMIT 1",
                Long.class,
                sourceKey,
                creatorId);
        return dups.isEmpty() ? Optional.empty() : Optional.ofNullable(dups.get(0));
    }

    public Optional<ExistingVideoHashRow> findExistingByHash(byte[] rawHash) {
        if (rawHash == null || rawHash.length != 32) {
            return Optional.empty();
        }
        List<ExistingVideoHashRow> list = jdbc.query(
                "SELECT v.id, v.title, v.creator_id, COALESCE(c.name, '') "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id "
                        + "WHERE v.video_hash = ? ORDER BY v.id DESC LIMIT 1",
                (rs, rowNum) -> new ExistingVideoHashRow(
                        rs.getLong(1), rs.getString(2), rs.getLong(3), nullToEmpty(rs.getString(4))),
                rawHash);
        return list.isEmpty() ? Optional.empty() : Optional.of(list.get(0));
    }

    public List<ArchivedVideoRow> findArchivedByBaseKeys(String platform, List<String> baseKeys) {
        if (baseKeys == null || baseKeys.isEmpty()) {
            return List.of();
        }
        List<String> clauses = new ArrayList<>(baseKeys.size());
        List<Object> args = new ArrayList<>(1 + baseKeys.size() * 2);
        args.add(platform);
        for (String base : baseKeys) {
            clauses.add("(v.source_key = ? OR v.source_key LIKE ? ESCAPE '\\\\')");
            args.add(base);
            args.add(escapeSqlLike(base) + ":%");
        }
        return jdbc.query(
                "SELECT v.id, v.source_key, v.source_url FROM video_item v JOIN creator c ON c.id = v.creator_id "
                        + "WHERE c.platform = ? AND ("
                        + String.join(" OR ", clauses)
                        + ") ORDER BY v.id DESC",
                (rs, rowNum) -> new ArchivedVideoRow(rs.getLong(1), rs.getString(2), rs.getString(3)),
                args.toArray());
    }

    public boolean lockVideoIfPresent(long videoId) {
        List<Long> ids = jdbc.queryForList("SELECT id FROM video_item WHERE id = ? FOR UPDATE", Long.class, videoId);
        return !ids.isEmpty();
    }

    public DeleteVideoRow findForDelete(long videoId) {
        Map<String, Object> cur = jdbc.queryForMap(
                "SELECT video_key, visual_model FROM video_item WHERE id = ?", videoId);
        return new DeleteVideoRow(asStr(cur.get("video_key")), asStr(cur.get("visual_model")));
    }

    public void deleteById(long videoId) {
        jdbc.update("DELETE FROM video_item WHERE id = ?", videoId);
    }

    public Optional<RedoVideoRow> findForRedoForUpdate(long videoId) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT v.source_url, v.ingest_mode, v.media_status, v.cc_status, v.asr_status, v.sprite_status, "
                        + "v.video_key, COALESCE(c.platform, 'other') AS platform "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id "
                        + "WHERE v.id = ? FOR UPDATE OF v",
                videoId);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> v = rows.get(0);
        return Optional.of(new RedoVideoRow(
                asStr(v.get("source_url")),
                asStr(v.get("ingest_mode")),
                asStr(v.get("media_status")),
                asStr(v.get("cc_status")),
                asStr(v.get("asr_status")),
                asStr(v.get("sprite_status")),
                asStr(v.get("video_key")),
                asStr(v.get("platform"))));
    }

    public SubtitleStatusRow findSubtitleStatuses(long videoId) {
        Map<String, Object> cur = jdbc.queryForMap(
                "SELECT asr_status, cc_status, sprite_status FROM video_item WHERE id = ?", videoId);
        return new SubtitleStatusRow(
                asStr(cur.get("asr_status")), asStr(cur.get("cc_status")), asStr(cur.get("sprite_status")));
    }

    public Optional<SummaryMetaRow> findSummaryMeta(long videoId) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT v.summary_status, v.summary_key, v.asr_key, v.cc_key, v.sprite_key, "
                        + "COALESCE(c.platform, 'other') AS platform, v.source_url "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
                videoId);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> r = rows.get(0);
        return Optional.of(new SummaryMetaRow(
                asStr(r.get("summary_status")),
                asStr(r.get("summary_key")),
                asStr(r.get("asr_key")),
                asStr(r.get("cc_key")),
                asStr(r.get("sprite_key")),
                asStr(r.get("platform")),
                asStr(r.get("source_url"))));
    }

    public Optional<VideoSnapshotRow> findSnapshotRow(long videoId) {
        List<Map<String, Object>> vRows = jdbc.queryForList(
                "SELECT id, duration_sec, video_key, cover_key, sprite_key, media_status, cc_status, asr_status, "
                        + "sprite_status, visual_status, visual_model, summary_status, norm_version "
                        + "FROM video_item WHERE id = ?",
                videoId);
        if (vRows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> v = vRows.get(0);
        return Optional.of(new VideoSnapshotRow(
                ((Number) v.get("id")).longValue(),
                ((Number) v.get("duration_sec")).intValue(),
                asStr(v.get("video_key")),
                asStr(v.get("cover_key")),
                asStr(v.get("sprite_key")),
                asStr(v.get("media_status")),
                asStr(v.get("cc_status")),
                asStr(v.get("asr_status")),
                asStr(v.get("sprite_status")),
                asStr(v.get("visual_status")),
                asStr(v.get("visual_model")),
                asStr(v.get("summary_status")),
                ((Number) v.get("norm_version")).intValue()));
    }

    public int countFiltered(VideoFilterCriteria criteria) {
        BuiltWhere bw = buildVideoWhere(criteria);
        Integer totalObj = jdbc.queryForObject(
                "SELECT COUNT(*) FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id" + bw.sql(),
                Integer.class,
                bw.args().toArray());
        return totalObj == null ? 0 : totalObj;
    }

    public List<VideoCatalogRow> listFilteredPage(
            VideoFilterCriteria criteria, String sort, int limit, long offset) {
        BuiltWhere bw = buildVideoWhere(criteria);
        String order = switch (sort == null ? "" : sort) {
            case "oldest" -> "v.id ASC";
            case "updated" -> "v.updated_at DESC, v.id DESC";
            case "title" -> "v.title ASC, v.id DESC";
            case "published" -> "v.pub_time DESC, v.id DESC";
            default -> "v.id DESC";
        };
        List<Object> queryArgs = new ArrayList<>(bw.args());
        queryArgs.add(limit);
        queryArgs.add(offset);
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT " + VIDEO_COLUMNS
                        + " FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id"
                        + bw.sql()
                        + " ORDER BY "
                        + order
                        + " LIMIT ? OFFSET ?",
                queryArgs.toArray());
        return rows.stream().map(r -> mapCatalogRow(r, false)).toList();
    }

    public List<MetaScoringRow> listFilteredMetaCandidates(VideoFilterCriteria criteria) {
        BuiltWhere bw = buildVideoWhere(criteria);
        return jdbc.query(
                "SELECT v.id, v.title, v.part_title, v.tags_json, v.source_url "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id"
                        + bw.sql(),
                (rs, rowNum) -> new MetaScoringRow(
                        rs.getLong(1), rs.getString(2), rs.getString(3), rs.getString(4), rs.getString(5)),
                bw.args().toArray());
    }

    public List<VideoCatalogRow> findCatalogRowsByIds(Collection<Long> ids) {
        if (ids == null || ids.isEmpty()) {
            return List.of();
        }
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT " + VIDEO_COLUMNS
                        + " FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id IN ("
                        + placeholders(ids.size())
                        + ")",
                ids.toArray());
        return rows.stream().map(r -> mapCatalogRow(r, false)).toList();
    }

    public Optional<VideoCatalogRow> findDetailById(long videoId) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT " + VIDEO_COLUMNS + ", v.tags_json"
                        + " FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
                videoId);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        return Optional.of(mapCatalogRow(rows.get(0), true));
    }

    public List<EsMetaSyncRow> findAllForEsMetaSync() {
        List<Map<String, Object>> rows = jdbc.queryForList(
                """
                SELECT v.id, v.title, v.part_title, v.source_url, v.tags_json,
                       v.creator_id, COALESCE(c.platform, '') AS platform,
                       COALESCE(UNIX_TIMESTAMP(v.pub_time), 0) AS pub_ts
                  FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id
                """);
        List<EsMetaSyncRow> out = new ArrayList<>(rows.size());
        for (Map<String, Object> r : rows) {
            out.add(new EsMetaSyncRow(
                    ((Number) r.get("id")).longValue(),
                    asStr(r.get("title")),
                    asStr(r.get("part_title")),
                    asStr(r.get("source_url")),
                    r.get("tags_json") == null ? null : r.get("tags_json").toString(),
                    ((Number) r.get("creator_id")).longValue(),
                    asStr(r.get("platform")),
                    ((Number) r.get("pub_ts")).longValue()));
        }
        return out;
    }

    public Optional<EsSubtitleSyncRow> findSubtitleSyncRow(long videoId) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                """
                SELECT v.creator_id, COALESCE(c.platform, '') AS platform,
                       COALESCE(UNIX_TIMESTAMP(v.pub_time), 0) AS pub_ts,
                       v.cc_status, v.cc_key, v.asr_status, v.asr_key
                  FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id
                 WHERE v.id = ?
                """,
                videoId);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> row = rows.get(0);
        return Optional.of(new EsSubtitleSyncRow(
                ((Number) row.get("creator_id")).longValue(),
                asStr(row.get("platform")),
                ((Number) row.get("pub_ts")).longValue(),
                asStr(row.get("cc_status")),
                asStr(row.get("cc_key")),
                asStr(row.get("asr_status")),
                asStr(row.get("asr_key"))));
    }

    public void updateNormVersion(long videoId, int normVersion) {
        jdbc.update("UPDATE video_item SET norm_version = ? WHERE id = ?", normVersion, videoId);
    }

    public List<Long> findSubtitleIdsToSync(boolean forceAll, int normVersion) {
        if (forceAll) {
            return jdbc.queryForList(
                    "SELECT id FROM video_item WHERE (cc_status != 'PENDING' OR asr_status != 'PENDING')",
                    Long.class);
        }
        return jdbc.queryForList(
                "SELECT id FROM video_item WHERE (cc_status != 'PENDING' OR asr_status != 'PENDING') AND norm_version != ?",
                Long.class,
                normVersion);
    }

    public List<AllVideoRow> findHydratedAllVideos(Collection<Long> videoIds) {
        if (videoIds == null || videoIds.isEmpty()) {
            return List.of();
        }
        String ph = placeholders(videoIds.size());
        return jdbc.query(
                "SELECT v.id, v.creator_id, COALESCE(c.name, ''), COALESCE(c.platform, 'other'), v.ingest_mode, "
                        + "v.title, v.part_title, v.cover_key, v.duration_sec, "
                        + "DATE_FORMAT(v.pub_time, '%Y-%m-%dT%H:%i:%sZ'), v.source_url, "
                        + "v.media_status, v.cc_status, v.asr_status, v.visual_status, v.summary_status, "
                        + "v.norm_version, v.visual_model, "
                        + LATEST_TASK_STATUS_EXPR
                        + " FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id IN ("
                        + ph
                        + ")",
                (rs, rowNum) -> {
                    String pubTime = rs.getString(10);
                    return new AllVideoRow(
                            rs.getLong(1),
                            rs.getLong(2),
                            nullToEmpty(rs.getString(3)),
                            nullToEmpty(rs.getString(4)),
                            nullToEmpty(rs.getString(5)),
                            nullToEmpty(rs.getString(6)),
                            nullToEmpty(rs.getString(7)),
                            nullToEmpty(rs.getString(8)),
                            rs.getInt(9),
                            (pubTime != null && !pubTime.isEmpty()) ? pubTime : null,
                            nullToEmpty(rs.getString(11)),
                            nullToEmpty(rs.getString(12)),
                            nullToEmpty(rs.getString(13)),
                            nullToEmpty(rs.getString(14)),
                            nullToEmpty(rs.getString(15)),
                            nullToEmpty(rs.getString(16)),
                            rs.getInt(17),
                            nullToEmpty(rs.getString(18)),
                            nullToEmpty(rs.getString(19)));
                },
                videoIds.toArray());
    }

    public Map<Long, SearchVideoRow> findSearchVideoRows(Collection<Long> ids, SearchFilterCriteria f) {
        Map<Long, SearchVideoRow> out = new HashMap<>();
        if (ids == null || ids.isEmpty()) {
            return out;
        }
        List<Object> args = new ArrayList<>(ids);
        StringBuilder sql = new StringBuilder(
                "SELECT v.id, v.creator_id, v.title, v.part_title, v.ingest_mode, v.cover_key, "
                        + "COALESCE(c.name, ''), COALESCE(c.platform, 'other'), v.duration_sec, "
                        + "DATE_FORMAT(v.pub_time, '%Y-%m-%dT%H:%i:%sZ'), v.source_url, "
                        + "v.cc_status, v.cc_key, v.asr_status, v.asr_key, v.sprite_key, v.media_status "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id "
                        + "WHERE v.id IN ("
                        + placeholders(ids.size())
                        + ")");
        appendSearchFilters(sql, args, f);
        jdbc.query(
                sql.toString(),
                rs -> {
                    long vid = rs.getLong(1);
                    String pubTime = rs.getString(10);
                    out.put(
                            vid,
                            new SearchVideoRow(
                                    vid,
                                    rs.getLong(2),
                                    nullToEmpty(rs.getString(3)),
                                    nullToEmpty(rs.getString(4)),
                                    nullToEmpty(rs.getString(5)),
                                    nullToEmpty(rs.getString(6)),
                                    nullToEmpty(rs.getString(7)),
                                    nullToEmpty(rs.getString(8)),
                                    rs.getInt(9),
                                    (pubTime != null && !pubTime.isEmpty()) ? pubTime : null,
                                    nullToEmpty(rs.getString(11)),
                                    nullToEmpty(rs.getString(12)),
                                    nullToEmpty(rs.getString(13)),
                                    nullToEmpty(rs.getString(14)),
                                    nullToEmpty(rs.getString(15)),
                                    nullToEmpty(rs.getString(16)),
                                    nullToEmpty(rs.getString(17))));
                },
                args.toArray());
        return out;
    }

    public Map<Long, MetaScoringRow> findMetaScoringRows(Collection<Long> ids, SearchFilterCriteria f) {
        Map<Long, MetaScoringRow> out = new HashMap<>();
        if (ids == null || ids.isEmpty()) {
            return out;
        }
        List<Object> args = new ArrayList<>(ids);
        StringBuilder sql = new StringBuilder(
                "SELECT v.id, v.title, v.part_title, v.tags_json, v.source_url "
                        + "FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id "
                        + "WHERE v.id IN ("
                        + placeholders(ids.size())
                        + ")");
        appendSearchFilters(sql, args, f);
        jdbc.query(
                sql.toString(),
                rs -> {
                    long vid = rs.getLong(1);
                    out.put(
                            vid,
                            new MetaScoringRow(
                                    vid, rs.getString(2), rs.getString(3), rs.getString(4), rs.getString(5)));
                },
                args.toArray());
        return out;
    }

    public Optional<WorkVideoContextRow> findWorkContext(long videoId) {
        List<Map<String, Object>> vRows = jdbc.queryForList(
                """
                SELECT v.creator_id, v.source_url, v.title, v.part_title,
                       COALESCE(v.description, '') AS description, v.duration_sec, v.pub_time, v.tags_json,
                       v.video_key, v.audio_key, v.cover_key, v.cc_key, v.asr_key, v.sprite_key,
                       c.platform, c.name AS creator_name
                  FROM video_item v JOIN creator c ON c.id = v.creator_id
                 WHERE v.id = ?
                """,
                videoId);
        if (vRows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> v = vRows.get(0);
        return Optional.of(new WorkVideoContextRow(
                ((Number) v.get("creator_id")).longValue(),
                asStr(v.get("source_url")),
                asStr(v.get("title")),
                asStr(v.get("part_title")),
                asStr(v.get("description")),
                ((Number) v.get("duration_sec")).intValue(),
                toUnixSeconds(v.get("pub_time")),
                v.get("tags_json") == null ? "" : v.get("tags_json").toString(),
                asStr(v.get("video_key")),
                asStr(v.get("audio_key")),
                asStr(v.get("cover_key")),
                asStr(v.get("cc_key")),
                asStr(v.get("asr_key")),
                asStr(v.get("sprite_key")),
                asStr(v.get("platform")),
                asStr(v.get("creator_name"))));
    }

    public MediaFactsRow findMediaFacts(long videoId) {
        Map<String, Object> cur = jdbc.queryForMap(
                "SELECT creator_id, video_key, audio_key, cover_key, cc_key, duration_sec FROM video_item WHERE id = ?",
                videoId);
        return new MediaFactsRow(
                ((Number) cur.get("creator_id")).longValue(),
                asStr(cur.get("video_key")),
                asStr(cur.get("audio_key")),
                asStr(cur.get("cover_key")),
                asStr(cur.get("cc_key")),
                ((Number) cur.get("duration_sec")).intValue());
    }

    public void updateMediaFacts(
            long videoId, String mediaStatus, String videoKey, String audioKey, String coverKey, int durationSec) {
        jdbc.update(
                "UPDATE video_item SET media_status = ?, video_key = ?, audio_key = ?, cover_key = ?, duration_sec = ? WHERE id = ?",
                mediaStatus,
                videoKey,
                audioKey,
                coverKey,
                durationSec,
                videoId);
    }

    public void updateCcTrack(long videoId, String ccStatus, String ccKey) {
        jdbc.update(
                "UPDATE video_item SET cc_status = ?, cc_key = ?, norm_version = 0 WHERE id = ?",
                ccStatus,
                ccKey,
                videoId);
    }

    public String findAsrKey(long videoId) {
        String k = jdbc.queryForObject("SELECT asr_key FROM video_item WHERE id = ?", String.class, videoId);
        return k == null ? "" : k;
    }

    public void updateAsrTrack(long videoId, String asrStatus, String asrKey) {
        jdbc.update(
                "UPDATE video_item SET asr_status = ?, asr_key = ?, norm_version = 0 WHERE id = ?",
                asrStatus,
                asrKey,
                videoId);
    }

    public String findSpriteKey(long videoId) {
        String k = jdbc.queryForObject("SELECT sprite_key FROM video_item WHERE id = ?", String.class, videoId);
        return k == null ? "" : k;
    }

    public void updateSpriteTrack(long videoId, String spriteStatus, String spriteKey, int backfillDurationSec) {
        jdbc.update(
                "UPDATE video_item SET sprite_status = ?, sprite_key = ?, "
                        + "duration_sec = CASE WHEN duration_sec = 0 AND ? > 0 THEN ? ELSE duration_sec END "
                        + "WHERE id = ?",
                spriteStatus,
                spriteKey,
                backfillDurationSec,
                backfillDurationSec,
                videoId);
    }

    public VisualContextRow findVisualContext(long videoId) {
        Map<String, Object> cur = jdbc.queryForMap(
                "SELECT v.creator_id, v.pub_time, v.visual_model, c.platform "
                        + "FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
                videoId);
        return new VisualContextRow(
                ((Number) cur.get("creator_id")).longValue(),
                toUnixSeconds(cur.get("pub_time")),
                asStr(cur.get("visual_model")),
                asStr(cur.get("platform")));
    }

    public void updateVisualTrack(long videoId, String visualStatus, String visualModel) {
        jdbc.update(
                "UPDATE video_item SET visual_status = ?, visual_model = ? WHERE id = ?",
                visualStatus,
                visualModel,
                videoId);
    }

    public String findSummaryKey(long videoId) {
        String k = jdbc.queryForObject("SELECT summary_key FROM video_item WHERE id = ?", String.class, videoId);
        return k == null ? "" : k;
    }

    public void updateSummaryTrack(long videoId, String summaryStatus, String summaryKey) {
        jdbc.update(
                "UPDATE video_item SET summary_status = ?, summary_key = ? WHERE id = ?",
                summaryStatus,
                summaryKey,
                videoId);
    }

    private static BuiltWhere buildVideoWhere(VideoFilterCriteria c) {
        List<String> where = new ArrayList<>();
        List<Object> args = new ArrayList<>();
        if (c.creatorId() > 0) {
            where.add("v.creator_id = ?");
            args.add(c.creatorId());
        }
        if (c.recalledIds() != null && !c.recalledIds().isEmpty()) {
            where.add("v.id IN (" + placeholders(c.recalledIds().size()) + ")");
            args.addAll(c.recalledIds());
        }
        if (c.platform() != null && !c.platform().isEmpty()) {
            where.add("c.platform = ?");
            args.add(c.platform());
        }
        if (c.fromUnix() > 0) {
            where.add("v.pub_time >= FROM_UNIXTIME(?)");
            args.add(c.fromUnix());
        }
        if (c.toUnix() > 0) {
            where.add("v.pub_time <= FROM_UNIXTIME(?)");
            args.add(c.toUnix());
        }

        String latestTask =
                "t.id = (SELECT MAX(t2.id) FROM video_task t2 WHERE t2.video_item_id = t.video_item_id AND t2.task_type = t.task_type)";
        String activeTask =
                "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status IN ('WAITING','PENDING','RUNNING') AND "
                        + latestTask
                        + ")";
        String failedTask =
                "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status = 'FAILED' AND "
                        + latestTask
                        + ")";
        String cancelledTask =
                "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status = 'CANCELLED' AND "
                        + latestTask
                        + ")";
        if (c.statusFilter() != null) {
            switch (c.statusFilter()) {
                case "processing" -> where.add(activeTask);
                case "failed" -> {
                    where.add("NOT " + activeTask);
                    where.add(failedTask);
                }
                case "cancelled" -> {
                    where.add("v.media_status <> 'READY'");
                    where.add("NOT " + activeTask);
                    where.add("NOT " + failedTask);
                    where.add(cancelledTask);
                }
                case "ready" -> {
                    where.add("v.media_status = 'READY'");
                    where.add("NOT " + activeTask);
                    where.add("NOT " + failedTask);
                }
                default -> {
                    // no status filter
                }
            }
        }
        String whereSql = where.isEmpty() ? "" : " WHERE " + String.join(" AND ", where);
        return new BuiltWhere(whereSql, args);
    }

    private static void appendSearchFilters(StringBuilder sql, List<Object> args, SearchFilterCriteria f) {
        if (f == null) {
            return;
        }
        if (f.creatorId() != null) {
            sql.append(" AND v.creator_id = ?");
            args.add(f.creatorId());
        }
        if (f.platform() != null && !f.platform().isEmpty()) {
            sql.append(" AND c.platform = ?");
            args.add(f.platform());
        }
        if (f.fromUnix() != null) {
            sql.append(" AND v.pub_time >= FROM_UNIXTIME(?)");
            args.add(f.fromUnix());
        }
        if (f.toUnix() != null) {
            sql.append(" AND v.pub_time <= FROM_UNIXTIME(?)");
            args.add(f.toUnix());
        }
    }

    private static VideoCatalogRow mapCatalogRow(Map<String, Object> r, boolean includeTags) {
        String desc = r.get("description") == null ? null : r.get("description").toString();
        String tagsJson = (includeTags && r.get("tags_json") != null) ? r.get("tags_json").toString() : null;
        return new VideoCatalogRow(
                ((Number) r.get("id")).longValue(),
                ((Number) r.get("creator_id")).longValue(),
                asStr(r.get("creator_name")),
                asStr(r.get("platform")),
                asStr(r.get("creator_space_url")),
                asStr(r.get("ingest_mode")),
                asStr(r.get("title")),
                asStr(r.get("part_title")),
                desc,
                tagsJson,
                ((Number) r.get("duration_sec")).intValue(),
                formatNullableTs(r.get("pub_time")),
                asStr(r.get("cover_key")),
                asStr(r.get("sprite_key")),
                ((Number) r.get("has_video")).intValue() != 0,
                asStr(r.get("source_url")),
                asStr(r.get("media_status")),
                asStr(r.get("cc_status")),
                asStr(r.get("asr_status")),
                asStr(r.get("sprite_status")),
                asStr(r.get("visual_status")),
                asStr(r.get("summary_status")),
                ((Number) r.get("norm_version")).intValue(),
                asStr(r.get("visual_model")),
                asStr(r.get("task_status")),
                formatTs(r.get("created_at")),
                formatTs(r.get("updated_at")));
    }

    private static String placeholders(int n) {
        return java.util.stream.IntStream.range(0, n).mapToObj(i -> "?").collect(Collectors.joining(","));
    }

    private static String escapeSqlLike(String s) {
        return s.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_");
    }

    private static String nullToEmpty(String s) {
        return s == null ? "" : s;
    }

    private static String asStr(Object o) {
        return o == null ? "" : o.toString();
    }

    private static long toUnixSeconds(Object obj) {
        if (obj instanceof Timestamp ts) {
            return ts.toInstant().getEpochSecond();
        }
        if (obj instanceof LocalDateTime ldt) {
            return ldt.toEpochSecond(ZoneOffset.UTC);
        }
        return 0L;
    }

    private static String formatTs(Object o) {
        if (o instanceof Timestamp ts) {
            return ts.toInstant().toString();
        }
        if (o instanceof LocalDateTime ldt) {
            return ldt.toInstant(ZoneOffset.UTC).toString();
        }
        return o == null ? "" : o.toString();
    }

    private static String formatNullableTs(Object o) {
        if (o == null) {
            return null;
        }
        String s = formatTs(o);
        return s.isEmpty() ? null : s;
    }
}
