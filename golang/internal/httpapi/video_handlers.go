package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/providers"
	"upseek/internal/search"
)

type creatorView struct {
	ID          uint64 `json:"id"`
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid"`
	Name        string `json:"name"`
	AvatarKey   string `json:"avatar_key"`
	SpaceURL    string `json:"space_url"`
	VideoCount  int    `json:"video_count"`
}

// creatorStats are aggregate pipeline coverage counters for one creator. The
// counts only include positive versions, matching the badges in the library
// where 0 and NULL both mean "no asset for this track".
type creatorStats struct {
	DurationSec  int64 `json:"duration_sec"`
	CCReady      int   `json:"cc_ready"`
	ASRReady     int   `json:"asr_ready"`
	IndexReady   int   `json:"index_ready"`
	VisualReady  int   `json:"visual_ready"`
	SummaryReady int   `json:"summary_ready"`
}

type creatorDetailView struct {
	creatorView
	CreatedAt      string       `json:"created_at"`
	UpdatedAt      string       `json:"updated_at"`
	LastArchivedAt *string      `json:"last_archived_at"`
	Stats          creatorStats `json:"stats"`
}

type videoView struct {
	ID              uint64  `json:"id"`
	CreatorID       uint64  `json:"creator_id"`
	CreatorName     string  `json:"creator_name"`
	Platform        string  `json:"platform"`
	CreatorSpaceURL string  `json:"creator_space_url"`
	ExternalID      string  `json:"external_id"`
	PartID          string  `json:"part_id"`
	PageNo          int     `json:"page_no"`
	IngestMode      string  `json:"ingest_mode"`
	Title           string  `json:"title"`
	PartTitle       string  `json:"part_title"`
	Description     *string `json:"description"`
	// Tags is populated by getVideo only; the list view would need one query per row.
	Tags        []string `json:"tags,omitempty"`
	DurationSec uint32   `json:"duration_sec"`
	PubTime     *string  `json:"pub_time"`
	CoverKey    string   `json:"cover_key"`
	SourceURL   string   `json:"source_url"`

	MediaVer   *uint64 `json:"media_ver"`
	CCVer      *uint64 `json:"cc_ver"`
	ASRVer     *uint64 `json:"asr_ver"`
	VisualVer  *uint64 `json:"visual_ver"`
	SummaryVer *uint64 `json:"summary_ver"`

	NormVersion uint32 `json:"norm_version"`
	VisualModel string `json:"visual_model"`
	VisualState string `json:"visual_state"`
	// TaskStatus is the newest task row for this item, used to distinguish a
	// cancelled ingest (no media, latest task CANCELLED) from one still queued.
	TaskStatus string `json:"task_status"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

const videoColumns = `v.id, v.creator_id, COALESCE(c.name, ''), c.platform, c.space_url, v.external_id, v.part_id, v.page_no, v.ingest_mode,
	v.title, v.part_title, v.description, v.duration_sec, v.pub_time,
	v.cover_key, v.source_url, v.media_ver, v.cc_ver, v.asr_ver, v.visual_ver, v.summary_ver,
	v.norm_version, v.visual_model, v.created_at, v.updated_at,
	COALESCE((SELECT t.status FROM video_task t WHERE t.video_item_id = v.id ORDER BY t.id DESC LIMIT 1), '')`

// listTags returns tag suggestions for the library filter dialog, ordered by
// how many archived items carry each tag.
func (s *Server) listTags(c *gin.Context) {
	ctx := c.Request.Context()
	limit := intParam(c, "limit", 50)
	if limit < 1 || limit > 200 {
		limit = 50
	}
	args := make([]any, 0, 2)
	where := "1 = 1"
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		// Match the tag itself, not "any tag of an item whose tags match": the
		// latter would surface unrelated tags from the same video.
		where = "tag_norm LIKE ?"
		args = append(args, "%"+strings.ToLower(q)+"%")
	}
	// Binary MIN: tag_raw itself is _ai_ci, where "Redis" and "redis" compare
	// equal, so a plain MIN may return either one on each run.
	rows, err := s.db.QueryContext(ctx,
		"SELECT MIN(tag_raw COLLATE utf8mb4_0900_bin), tag_norm, COUNT(*) FROM video_tag WHERE "+where+
			" GROUP BY tag_norm ORDER BY COUNT(*) DESC, tag_norm ASC LIMIT ?", append(args, limit)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer rows.Close()

	type tagCount struct {
		Tag   string `json:"tag"`
		Count int    `json:"count"`
	}
	items := make([]tagCount, 0, limit)
	for rows.Next() {
		var t tagCount
		var norm string
		if err := rows.Scan(&t.Tag, &norm, &t.Count); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		items = append(items, t)
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) listCreators(c *gin.Context) {
	ctx := c.Request.Context()
	page := intParam(c, "page", 1)
	size := intParam(c, "size", 20)
	if size < 1 || size > 100 {
		size = 20
	}
	offset := (page - 1) * size
	if offset < 0 {
		offset = 0
	}
	q := strings.TrimSpace(c.Query("q"))
	where := ""
	args := make([]any, 0, 2)
	if q != "" {
		where = " WHERE c.name LIKE ? OR c.platform_uid LIKE ?"
		args = append(args, "%"+q+"%", "%"+q+"%")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM creator c"+where, args...).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	// Keep the reported page inside the result set so a stale client that asks
	// for a page past the end gets the last page instead of an empty payload.
	maxPage := 1
	if total > 0 {
		maxPage = (total + size - 1) / size
	}
	if page < 1 {
		page = 1
	}
	if page > maxPage {
		page = maxPage
	}
	offset = (page - 1) * size
	var videoTotal int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM video_item").Scan(&videoTotal); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	platformRows, err := s.db.QueryContext(ctx, "SELECT DISTINCT platform FROM creator WHERE platform <> '' ORDER BY platform")
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	platforms := make([]string, 0, 4)
	for platformRows.Next() {
		var p string
		if err := platformRows.Scan(&p); err != nil {
			platformRows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		platforms = append(platforms, p)
	}
	platformRows.Close()

	rows, err := s.db.QueryContext(ctx,
		"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, COUNT(v.id) "+
			"FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id "+where+
			" GROUP BY c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url "+
			"ORDER BY c.id DESC LIMIT ? OFFSET ?",
		append(args, size, offset)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer rows.Close()

	items := make([]creatorView, 0, size)
	for rows.Next() {
		var v creatorView
		if err := rows.Scan(&v.ID, &v.Platform, &v.PlatformUID, &v.Name, &v.AvatarKey, &v.SpaceURL, &v.VideoCount); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		items = append(items, v)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size, "video_total": videoTotal, "platforms": platforms})
}

func (s *Server) getCreator(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "bad_creator_id")
		return
	}

	var v creatorDetailView
	var lastArchived sql.NullString
	if err := s.db.QueryRowContext(ctx, `
		SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url,
		       c.created_at, c.updated_at,
		       COUNT(v.id),
		       COALESCE(SUM(v.duration_sec), 0),
		       COALESCE(SUM(CASE WHEN v.cc_ver IS NOT NULL AND v.cc_ver > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.asr_ver IS NOT NULL AND v.asr_ver > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.norm_version > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.visual_ver IS NOT NULL AND v.visual_ver > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.summary_ver IS NOT NULL AND v.summary_ver > 0 THEN 1 ELSE 0 END), 0),
		       MAX(v.created_at)
		FROM creator c
		LEFT JOIN video_item v ON v.creator_id = c.id
		WHERE c.id = ?
		GROUP BY c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, c.created_at, c.updated_at`, id).
		Scan(&v.ID, &v.Platform, &v.PlatformUID, &v.Name, &v.AvatarKey, &v.SpaceURL,
			&v.CreatedAt, &v.UpdatedAt, &v.VideoCount, &v.Stats.DurationSec,
			&v.Stats.CCReady, &v.Stats.ASRReady, &v.Stats.IndexReady,
			&v.Stats.VisualReady, &v.Stats.SummaryReady, &lastArchived); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "creator_not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if lastArchived.Valid {
		value := lastArchived.String
		v.LastArchivedAt = &value
	}
	c.JSON(http.StatusOK, v)
}

func (s *Server) listVideos(c *gin.Context) {
	ctx := c.Request.Context()

	creatorID, _ := strconv.ParseUint(c.Query("creator_id"), 10, 64)
	page := intParam(c, "page", 1)
	size := intParam(c, "size", 20)
	if size < 1 || size > 100 {
		size = 20
	}
	// OFFSET must stay non-negative even for a hand-crafted huge page; the
	// arithmetic is done in int64 and clamped, so the query simply returns an
	// empty page instead of failing on an overflowed offset.
	const maxListOffset = int64(1<<31 - 1)
	var offset int64
	if page > 1 {
		p := int64(page - 1)
		if p > maxListOffset/int64(size) {
			offset = maxListOffset
		} else {
			offset = p * int64(size)
		}
	}

	where := make([]string, 0, 4)
	args := make([]any, 0, 6)
	if creatorID != 0 {
		where = append(where, "v.creator_id = ?")
		args = append(args, creatorID)
	}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		// Title matching comes from the meta documents: a phrase query over the
		// positional n-gram fields already enforces a contiguous run, so the
		// substring semantics of LIKE survive without scanning video_item.
		ids, err := s.search.RecallMeta(ctx, search.SplitTerms(q))
		if err != nil {
			fail(c, http.StatusInternalServerError, "search_error")
			return
		}
		// The tag branch stays on the dictionary; its correlated EXISTS hits the
		// (video_item_id, tag_norm) primary key, one lookup per row.
		branch := "EXISTS (SELECT 1 FROM video_tag vt WHERE vt.video_item_id = v.id AND vt.tag_norm LIKE ?)"
		qArgs := []any{"%" + strings.ToLower(q) + "%"}
		if len(ids) > 0 {
			ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			branch = "v.id IN (" + ph + ") OR " + branch
			qArgs = make([]any, 0, len(ids)+1)
			for _, id := range ids {
				qArgs = append(qArgs, id)
			}
			qArgs = append(qArgs, "%"+strings.ToLower(q)+"%")
		}
		where = append(where, "("+branch+")")
		args = append(args, qArgs...)
	}
	// Repeated ?tag= values are ANDed: each one adds an independent EXISTS, so
	// two tags mean "carries both".
	for _, tag := range c.QueryArray("tag") {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		// Matching on tag_norm keeps the filter case-insensitive and index-backed;
		// the fold happens in db.InsertVideoTags, so the parameter gets the same
		// one here.
		where = append(where, "EXISTS (SELECT 1 FROM video_tag vt WHERE vt.video_item_id = v.id AND vt.tag_norm = ?)")
		args = append(args, strings.ToLower(tag))
	}
	if platform := strings.TrimSpace(c.Query("platform")); platform != "" {
		where = append(where, "c.platform = ?")
		args = append(args, platform)
	}
	// A redo leaves the old task rows behind. Status filters must therefore look
	// at the newest row per task type, or a repaired item stays “failed” forever.
	latestTask := "t.id = (SELECT MAX(t2.id) FROM video_task t2 WHERE t2.video_item_id = t.video_item_id AND t2.task_type = t.task_type)"
	activeTask := "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status IN ('WAITING','PENDING','RUNNING') AND " + latestTask + ")"
	failedTask := "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status = 'FAILED' AND " + latestTask + ")"
	cancelledTask := "EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status = 'CANCELLED' AND " + latestTask + ")"
	switch c.Query("status") {
	case "processing":
		where = append(where, activeTask)
	case "failed":
		where = append(where, "NOT "+activeTask, failedTask)
	case "cancelled":
		// Cancelling keeps the row but leaves no media. These are the empty
		// archive entries users need a way to find and delete.
		where = append(where, "COALESCE(v.media_ver, 0) = 0", "NOT "+activeTask, "NOT "+failedTask, cancelledTask)
	case "ready":
		// “就绪” means the archived media object exists; a cancelled ingest may
		// have no non-terminal task yet no media at all, and must not look ready.
		where = append(where, "v.media_ver IS NOT NULL AND v.media_ver > 0",
			"NOT "+activeTask, "NOT "+failedTask)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id"+whereSQL, args...).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	order := "v.id DESC"
	switch c.Query("sort") {
	case "oldest":
		order = "v.id ASC"
	case "updated":
		order = "v.updated_at DESC, v.id DESC"
	case "title":
		order = "v.title ASC, v.id DESC"
	case "published":
		// Creator pages read chronologically; NULL pub_time sorts last so local
		// uploads without platform metadata stay at the end instead of leading.
		order = "v.pub_time IS NULL, v.pub_time DESC, v.id DESC"
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT "+videoColumns+" FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id"+
			whereSQL+" ORDER BY "+order+" LIMIT ? OFFSET ?",
		append(args, size, offset)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer rows.Close()

	active, aerr := providers.LoadVisual(ctx, s.cfg)
	items := make([]videoView, 0, size)
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		s.markVisualState(ctx, &v, active.Space, aerr == nil)
		items = append(items, v)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

// getCover streams the archived cover through the authenticated API. A plain
// <img src> cannot attach a Bearer header, so the session cookie is what makes
// cover rendering work for the SPA; the object key itself never leaves the DB.
func (s *Server) getCover(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return
	}
	ctx := c.Request.Context()
	var key string
	if err := s.db.QueryRowContext(ctx, "SELECT cover_key FROM video_item WHERE id = ?", id).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if key == "" {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	// The URL version is the client's cache key; folding it into the ETag lets a
	// conditional request avoid the S3 round-trip after the cover was replaced.
	etag := fmt.Sprintf("%q", key)
	if v := c.Query("v"); v != "" {
		etag = fmt.Sprintf("%q", key+":"+v)
	}
	c.Header("Cache-Control", "private, max-age=300")
	c.Header("ETag", etag)
	if inm := c.GetHeader("If-None-Match"); inm != "" && inm == etag {
		c.Status(http.StatusNotModified)
		return
	}
	raw, err := s.blob.GetBytes(ctx, s.blob.Perm, key)
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	// Covers are immutable per media generation; a short private cache is enough
	// to avoid a second S3 round-trip on the same render without leaking across
	// users through a shared proxy.
	c.Data(http.StatusOK, "image/webp", raw)
}

// getCreatorAvatar streams the archived creator avatar through the same
// cookie-authenticated path as covers; a missing avatar is a normal empty state
// for creators first seen through a video URL before MEDIA stored one.
func (s *Server) getCreatorAvatar(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "bad_creator_id")
		return
	}
	ctx := c.Request.Context()
	var key string
	if err := s.db.QueryRowContext(ctx, "SELECT avatar_key FROM creator WHERE id = ?", id).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "creator_not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if key == "" {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	c.Header("Cache-Control", "private, max-age=300")
	raw, err := s.blob.GetBytes(ctx, s.blob.Perm, key)
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	c.Data(http.StatusOK, "image/webp", raw)
}

func (s *Server) getVideo(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id")
		return
	}

	row := s.db.QueryRowContext(c.Request.Context(),
		"SELECT "+videoColumns+" FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id = ?", id)
	v, err := scanVideo(row)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := s.loadVideoTags(c.Request.Context(), &v); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	active, aerr := providers.LoadVisual(c.Request.Context(), s.cfg)
	s.markVisualState(c.Request.Context(), &v, active.Space, aerr == nil)
	c.JSON(http.StatusOK, v)
}

// loadVideoTags fills the dictionary rows for one item. tag_norm is the primary
// key prefix, so the rows already come back in a stable order.
func (s *Server) loadVideoTags(ctx context.Context, v *videoView) error {
	rows, err := s.db.QueryContext(ctx,
		"SELECT tag_raw FROM video_tag WHERE video_item_id = ? ORDER BY tag_norm", v.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return err
		}
		v.Tags = append(v.Tags, tag)
	}
	return rows.Err()
}

// markVisualState derives OUTDATED when the archived generation belongs to a
// space that is no longer the active model (§2.3).
func (s *Server) markVisualState(ctx context.Context, v *videoView, activeSpace string, activeOK bool) {
	if v.VisualVer == nil || *v.VisualVer == 0 {
		return
	}
	if !activeOK || v.VisualModel == "" || v.VisualModel != activeSpace || !providers.HasSpace(ctx, s.cfg, v.VisualModel) {
		v.VisualState = "OUTDATED"
		return
	}
	v.VisualState = "READY"
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanVideo(sc rowScanner) (videoView, error) {
	var (
		v        videoView
		desc     sql.NullString
		pub      sql.NullTime
		mediaVer sql.NullInt64
		ccVer    sql.NullInt64
		asrVer   sql.NullInt64
		visVer   sql.NullInt64
		sumVer   sql.NullInt64
		created  time.Time
		updated  time.Time
	)
	if err := sc.Scan(&v.ID, &v.CreatorID, &v.CreatorName, &v.Platform, &v.CreatorSpaceURL, &v.ExternalID, &v.PartID, &v.PageNo, &v.IngestMode,
		&v.Title, &v.PartTitle, &desc, &v.DurationSec, &pub,
		&v.CoverKey, &v.SourceURL, &mediaVer, &ccVer, &asrVer, &visVer, &sumVer,
		&v.NormVersion, &v.VisualModel, &created, &updated, &v.TaskStatus); err != nil {
		return videoView{}, err
	}
	if desc.Valid {
		v.Description = &desc.String
	}
	if pub.Valid {
		s := pub.Time.Format("2006-01-02T15:04:05Z07:00")
		v.PubTime = &s
	}
	v.MediaVer = nullU64(mediaVer)
	v.CCVer = nullU64(ccVer)
	v.ASRVer = nullU64(asrVer)
	v.VisualVer = nullU64(visVer)
	v.SummaryVer = nullU64(sumVer)
	v.CreatedAt = created.Format(time.RFC3339)
	v.UpdatedAt = updated.Format(time.RFC3339)
	return v, nil
}

func nullU64(n sql.NullInt64) *uint64 {
	if !n.Valid {
		return nil
	}
	u := uint64(n.Int64)
	return &u
}

func intParam(c *gin.Context, key string, def int) int {
	raw := c.Query(key)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return def
	}
	return n
}
