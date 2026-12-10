package com.upseek.dal.repo;

import java.sql.Timestamp;
import java.time.LocalDateTime;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.stream.Collectors;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Repository;

/**
 * Custom SQL data-access repository for {@code creator} table queries, joins,
 * aggregations, and row-level locking. Keeps {@link JdbcTemplate} strictly inside {@code dal}.
 */
@Repository
public class CreatorRepository {

    public record CreatorRow(
            long id, String platform, String platformUid, String name, String avatarKey, String spaceUrl) {}

    public record CreatorWithCountRow(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarKey,
            String spaceUrl,
            int videoCount) {}

    public record CreatorPreviewRow(long id, String name, String spaceUrl, String avatarKey) {}

    public record CreatorDetailRow(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarKey,
            String spaceUrl,
            int videoCount,
            String createdAt,
            String updatedAt,
            String lastArchivedAt,
            long durationSec,
            int ccReady,
            int asrReady,
            int indexReady,
            int visualReady,
            int summaryReady) {}

    private final JdbcTemplate jdbc;

    public CreatorRepository(JdbcTemplate jdbc) {
        this.jdbc = jdbc;
    }

    public Optional<String> findPlatformById(long creatorId) {
        List<String> platforms = jdbc.queryForList(
                "SELECT platform FROM creator WHERE id = ?", String.class, creatorId);
        if (platforms.isEmpty()) {
            return Optional.empty();
        }
        String p = platforms.get(0);
        return Optional.of(p == null ? "" : p);
    }

    public Optional<CreatorPreviewRow> findPreviewByPlatformAndUid(String platform, String uid) {
        List<CreatorPreviewRow> rows = jdbc.query(
                "SELECT id, name, space_url, avatar_key FROM creator WHERE platform = ? AND platform_uid = ? LIMIT 1",
                (rs, rowNum) -> new CreatorPreviewRow(
                        rs.getLong(1),
                        nullToEmpty(rs.getString(2)),
                        nullToEmpty(rs.getString(3)),
                        nullToEmpty(rs.getString(4))),
                platform,
                uid);
        return rows.isEmpty() ? Optional.empty() : Optional.of(rows.get(0));
    }

    public Long lockById(long creatorId) {
        return jdbc.queryForObject("SELECT id FROM creator WHERE id = ? FOR UPDATE", Long.class, creatorId);
    }

    public Long upsertAndFindId(String platform, String uid, String name, String spaceUrl) {
        jdbc.update(
                "INSERT INTO creator (platform, platform_uid, name, space_url) VALUES (?, ?, ?, ?) "
                        + "ON DUPLICATE KEY UPDATE name = VALUES(name), "
                        + "space_url = IF(VALUES(space_url) = '', space_url, VALUES(space_url))",
                platform,
                uid,
                name,
                spaceUrl);
        return jdbc.queryForObject(
                "SELECT id FROM creator WHERE platform = ? AND platform_uid = ?", Long.class, platform, uid);
    }

    public List<String> listDistinctPlatforms() {
        return jdbc.queryForList(
                "SELECT DISTINCT platform FROM creator WHERE platform <> '' ORDER BY platform", String.class);
    }

    public int countCreators(String platform) {
        Integer totalObj = (platform == null || platform.isEmpty())
                ? jdbc.queryForObject("SELECT COUNT(*) FROM creator c", Integer.class)
                : jdbc.queryForObject("SELECT COUNT(*) FROM creator c WHERE c.platform = ?", Integer.class, platform);
        return totalObj == null ? 0 : totalObj;
    }

    public List<CreatorRow> listCreatorsPage(String platform, int limit, int offset) {
        boolean hasPlatform = platform != null && !platform.isEmpty();
        String where = hasPlatform ? " WHERE c.platform = ?" : "";
        List<Object> args = new ArrayList<>(3);
        if (hasPlatform) {
            args.add(platform);
        }
        args.add(limit);
        args.add(offset);
        return jdbc.query(
                "SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url "
                        + "FROM creator c"
                        + where
                        + " ORDER BY c.id DESC LIMIT ? OFFSET ?",
                (rs, rowNum) -> new CreatorRow(
                        rs.getLong(1),
                        nullToEmpty(rs.getString(2)),
                        nullToEmpty(rs.getString(3)),
                        nullToEmpty(rs.getString(4)),
                        nullToEmpty(rs.getString(5)),
                        nullToEmpty(rs.getString(6))),
                args.toArray());
    }

    public List<CreatorRow> listCreatorsForSearch(String platform) {
        boolean hasPlatform = platform != null && !platform.isEmpty();
        String sql = hasPlatform
                ? "SELECT id, platform, platform_uid, name, avatar_key, space_url FROM creator WHERE platform = ?"
                : "SELECT id, platform, platform_uid, name, avatar_key, space_url FROM creator";
        if (hasPlatform) {
            return jdbc.query(sql, CreatorRepository::mapCreatorRow, platform);
        }
        return jdbc.query(sql, CreatorRepository::mapCreatorRow);
    }

    public List<CreatorWithCountRow> findWithVideoCountByIds(Collection<Long> creatorIds) {
        if (creatorIds == null || creatorIds.isEmpty()) {
            return List.of();
        }
        String ph = placeholders(creatorIds.size());
        return jdbc.query(
                """
                SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, COUNT(v.id)
                  FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id
                 WHERE c.id IN (""" + ph + ") GROUP BY c.id",
                (rs, rowNum) -> new CreatorWithCountRow(
                        rs.getLong(1),
                        nullToEmpty(rs.getString(2)),
                        nullToEmpty(rs.getString(3)),
                        nullToEmpty(rs.getString(4)),
                        nullToEmpty(rs.getString(5)),
                        nullToEmpty(rs.getString(6)),
                        rs.getInt(7)),
                creatorIds.toArray());
    }

    public Optional<CreatorDetailRow> findDetailById(long id, int normVersion, String activeSpace) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                """
                SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url,
                       c.created_at, c.updated_at,
                       COUNT(v.id) AS video_count,
                       COALESCE(SUM(v.duration_sec), 0) AS duration_sec,
                       COALESCE(SUM(CASE WHEN v.cc_status = 'READY' THEN 1 ELSE 0 END), 0) AS cc_ready,
                       COALESCE(SUM(CASE WHEN v.asr_status = 'READY' THEN 1 ELSE 0 END), 0) AS asr_ready,
                       COALESCE(SUM(CASE WHEN (v.cc_status = 'READY' OR v.asr_status = 'READY') AND v.norm_version = ? THEN 1 ELSE 0 END), 0) AS index_ready,
                       COALESCE(SUM(CASE WHEN v.visual_status = 'READY' AND (? = '' OR v.visual_model = ?) THEN 1 ELSE 0 END), 0) AS visual_ready,
                       COALESCE(SUM(CASE WHEN v.summary_status = 'READY' THEN 1 ELSE 0 END), 0) AS summary_ready,
                       DATE_FORMAT(MAX(v.created_at), '%Y-%m-%dT%H:%i:%sZ') AS last_archived_at
                  FROM creator c
                  LEFT JOIN video_item v ON v.creator_id = c.id
                 WHERE c.id = ?
                 GROUP BY c.id
                """,
                normVersion,
                activeSpace,
                activeSpace,
                id);
        if (rows.isEmpty()) {
            return Optional.empty();
        }
        Map<String, Object> r = rows.get(0);
        String lastArch = r.get("last_archived_at") == null ? null : r.get("last_archived_at").toString();
        if (lastArch != null && lastArch.isEmpty()) {
            lastArch = null;
        }
        return Optional.of(new CreatorDetailRow(
                ((Number) r.get("id")).longValue(),
                asStr(r.get("platform")),
                asStr(r.get("platform_uid")),
                asStr(r.get("name")),
                asStr(r.get("avatar_key")),
                asStr(r.get("space_url")),
                ((Number) r.get("video_count")).intValue(),
                formatTs(r.get("created_at")),
                formatTs(r.get("updated_at")),
                lastArch,
                ((Number) r.get("duration_sec")).longValue(),
                ((Number) r.get("cc_ready")).intValue(),
                ((Number) r.get("asr_ready")).intValue(),
                ((Number) r.get("index_ready")).intValue(),
                ((Number) r.get("visual_ready")).intValue(),
                ((Number) r.get("summary_ready")).intValue()));
    }

    public void fillEmptySpaceUrlByPlatformUid(String spaceUrl, String platform, String uid) {
        jdbc.update(
                "UPDATE creator SET space_url = ? WHERE platform = ? AND platform_uid = ? AND space_url = ''",
                spaceUrl,
                platform,
                uid);
    }

    public void fillEmptySpaceUrlById(String spaceUrl, long creatorId) {
        jdbc.update("UPDATE creator SET space_url = ? WHERE id = ? AND space_url = ''", spaceUrl, creatorId);
    }

    public CreatorWithCountRow findWithVideoCountByUid(String platform, String uid) {
        Map<String, Object> r = jdbc.queryForMap(
                """
                SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, COUNT(v.id) AS cnt
                  FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id
                 WHERE c.platform = ? AND c.platform_uid = ?
                 GROUP BY c.id
                """,
                platform,
                uid);
        return new CreatorWithCountRow(
                ((Number) r.get("id")).longValue(),
                asStr(r.get("platform")),
                asStr(r.get("platform_uid")),
                asStr(r.get("name")),
                asStr(r.get("avatar_key")),
                asStr(r.get("space_url")),
                ((Number) r.get("cnt")).intValue());
    }

    public boolean claimEmptyAvatarKey(long creatorId, String avatarKey) {
        return jdbc.update("UPDATE creator SET avatar_key = ? WHERE id = ? AND avatar_key = ''", avatarKey, creatorId)
                > 0;
    }

    public String findAvatarKeyById(long creatorId) {
        List<String> existing = jdbc.queryForList(
                "SELECT avatar_key FROM creator WHERE id = ?", String.class, creatorId);
        return existing.isEmpty() || existing.get(0) == null ? "" : existing.get(0);
    }

    public String lockAvatarKeyById(long creatorId) {
        String key = jdbc.queryForObject("SELECT avatar_key FROM creator WHERE id = ? FOR UPDATE", String.class, creatorId);
        return key == null ? "" : key;
    }

    public void updateAvatarKey(long creatorId, String avatarKey) {
        jdbc.update("UPDATE creator SET avatar_key = ? WHERE id = ?", avatarKey, creatorId);
    }

    private static CreatorRow mapCreatorRow(java.sql.ResultSet rs, int rowNum) throws java.sql.SQLException {
        return new CreatorRow(
                rs.getLong(1),
                nullToEmpty(rs.getString(2)),
                nullToEmpty(rs.getString(3)),
                nullToEmpty(rs.getString(4)),
                nullToEmpty(rs.getString(5)),
                nullToEmpty(rs.getString(6)));
    }

    private static String placeholders(int n) {
        return java.util.stream.IntStream.range(0, n).mapToObj(i -> "?").collect(Collectors.joining(","));
    }

    private static String nullToEmpty(String s) {
        return s == null ? "" : s;
    }

    private static String asStr(Object o) {
        return o == null ? "" : o.toString();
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
}
