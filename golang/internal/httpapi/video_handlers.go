package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/db"
	"upseek/internal/orchestrator"
	"upseek/internal/providers"
	"upseek/internal/search"
)

type creatorView struct {
	ID          uint64 `json:"id"`
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid"`
	Name        string `json:"name"`
	AvatarHash  string `json:"avatar_hash"`
	SpaceURL    string `json:"space_url"`
	VideoCount  int    `json:"video_count"`
}

// creatorStats are aggregate pipeline coverage counters for one creator,
// aligned with video_item track statuses (DESIGN_v2 §6.1).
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
	IngestMode      string  `json:"ingest_mode"`
	Title           string  `json:"title"`
	PartTitle       string  `json:"part_title"`
	Description     *string `json:"description"`
	// Tags is populated by getVideo only; the list view avoids parsing JSON per row.
	Tags        []string `json:"tags,omitempty"`
	DurationSec uint32   `json:"duration_sec"`
	PubTime     *string  `json:"pub_time"`
	CoverHash   string   `json:"cover_hash"`
	SpriteHash  string   `json:"sprite_hash"`
	HasVideo    bool     `json:"has_video"`
	SourceURL   string   `json:"source_url"`

	MediaStatus   string `json:"media_status"`
	CCStatus      string `json:"cc_status"`
	ASRStatus     string `json:"asr_status"`
	SpriteStatus  string `json:"sprite_status"`
	VisualStatus  string `json:"visual_status"`
	SummaryStatus string `json:"summary_status"`

	NormVersion uint32 `json:"norm_version"`
	VisualModel string `json:"visual_model"`
	VisualState string `json:"visual_state"`
	// TaskStatus is the newest task row for this item, used to distinguish a
	// cancelled ingest (no media, latest task CANCELLED) from one still queued.
	TaskStatus string `json:"task_status"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

const videoColumns = `v.id, v.creator_id, COALESCE(c.name, ''), COALESCE(c.platform, 'other'), COALESCE(c.space_url, ''), v.ingest_mode,
	v.title, v.part_title, v.description, v.duration_sec, v.pub_time,
	v.cover_hash, v.sprite_hash, v.video_hash IS NOT NULL, v.source_url,
	v.media_status, v.cc_status, v.asr_status, v.sprite_status, v.visual_status, v.summary_status,
	v.norm_version, v.visual_model, v.created_at, v.updated_at,
	` + db.LatestTaskStatusExpr

func (s *Server) listCreators(c *gin.Context) {
	ctx := c.Request.Context()
	page := intParam(c, "page", 1)
	size := intParam(c, "size", 20)
	if size < 1 || size > 100 {
		size = 20
	}
	q := strings.TrimSpace(c.Query("q"))
	platform := strings.TrimSpace(c.Query("platform"))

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
			_ = platformRows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		platforms = append(platforms, p)
	}
	_ = platformRows.Close()
	if err := platformRows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	if q != "" {
		if s.search == nil {
			fail(c, http.StatusServiceUnavailable, "search_unavailable")
			return
		}
		matched, total, serr := s.search.SearchCreators(ctx, q, platform, page, size)
		if serr != nil {
			fail(c, http.StatusInternalServerError, "search_error")
			return
		}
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
		items := make([]creatorView, 0, len(matched))
		for _, m := range matched {
			items = append(items, creatorView{
				ID:          m.ID,
				Platform:    m.Platform,
				PlatformUID: m.PlatformUID,
				Name:        m.Name,
				AvatarHash:  m.AvatarHash,
				SpaceURL:    m.SpaceURL,
				VideoCount:  m.VideoCount,
			})
		}
		c.JSON(http.StatusOK, gin.H{
			"items":       items,
			"total":       total,
			"page":        page,
			"size":        size,
			"video_total": videoTotal,
			"platforms":   platforms,
		})
		return
	}

	var (
		where string
		args  []any
	)
	if platform != "" {
		where = " WHERE c.platform = ?"
		args = append(args, platform)
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM creator c"+where, args...).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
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
	offset := (page - 1) * size

	rows, err := s.db.QueryContext(ctx,
		"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_hash, c.space_url "+
			"FROM creator c"+where+" ORDER BY c.id DESC LIMIT ? OFFSET ?",
		append(args, size, offset)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	items := make([]creatorView, 0, size)
	for rows.Next() {
		var (
			v          creatorView
			avatarHash []byte
		)
		if err := rows.Scan(&v.ID, &v.Platform, &v.PlatformUID, &v.Name, &avatarHash, &v.SpaceURL); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		v.AvatarHash = cas.EncodeHex(avatarHash)
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(items) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(items)), ",")
		countArgs := make([]any, len(items))
		for i, it := range items {
			countArgs[i] = it.ID
		}
		countRows, err := s.db.QueryContext(ctx,
			"SELECT creator_id, COUNT(*) FROM video_item WHERE creator_id IN ("+ph+") GROUP BY creator_id",
			countArgs...)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		defer func() { _ = countRows.Close() }()
		counts := make(map[uint64]int, len(items))
		for countRows.Next() {
			var cid uint64
			var cnt int
			if err := countRows.Scan(&cid, &cnt); err != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			counts[cid] = cnt
		}
		if err := countRows.Err(); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		for i := range items {
			items[i].VideoCount = counts[items[i].ID]
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"items":       items,
		"total":       total,
		"page":        page,
		"size":        size,
		"video_total": videoTotal,
		"platforms":   platforms,
	})
}

func (s *Server) getCreator(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "bad_creator_id")
		return
	}

	activeSpace := ""
	if activeVis, verr := providers.LoadVisual(ctx, s.cfg); verr == nil {
		activeSpace = activeVis.Space
	}

	var (
		v            creatorDetailView
		avatarHash   []byte
		createdAt    time.Time
		updatedAt    time.Time
		lastArchived sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_hash, c.space_url,
		       c.created_at, c.updated_at,
		       COUNT(v.id),
		       COALESCE(SUM(v.duration_sec), 0),
		       COALESCE(SUM(CASE WHEN v.cc_status = 'READY' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.asr_status = 'READY' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN (v.cc_status = 'READY' OR v.asr_status = 'READY') AND v.norm_version = ? THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.visual_status = 'READY' AND (? = '' OR v.visual_model = ?) THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN v.summary_status = 'READY' THEN 1 ELSE 0 END), 0),
		       DATE_FORMAT(MAX(v.created_at), '%Y-%m-%dT%H:%i:%sZ')
		FROM creator c
		LEFT JOIN video_item v ON v.creator_id = c.id
		WHERE c.id = ?
		GROUP BY c.id`,
		orchestrator.CurrentNormVersion, activeSpace, activeSpace, id,
	).Scan(
		&v.ID, &v.Platform, &v.PlatformUID, &v.Name, &avatarHash, &v.SpaceURL,
		&createdAt, &updatedAt, &v.VideoCount, &v.Stats.DurationSec,
		&v.Stats.CCReady, &v.Stats.ASRReady, &v.Stats.IndexReady,
		&v.Stats.VisualReady, &v.Stats.SummaryReady, &lastArchived,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "creator_not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	v.AvatarHash = cas.EncodeHex(avatarHash)
	v.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	v.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	if lastArchived.Valid && lastArchived.String != "" {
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

	q := strings.TrimSpace(c.Query("q"))
	platform := strings.TrimSpace(c.Query("platform"))
	from := int64Query(c, "from_unix")
	to := int64Query(c, "to_unix")

	where := make([]string, 0, 4)
	args := make([]any, 0, 6)
	if creatorID != 0 {
		where = append(where, "v.creator_id = ?")
		args = append(args, creatorID)
	}
	if q != "" {
		var mf search.Filters
		if creatorID != 0 {
			cid := creatorID
			mf.CreatorID = &cid
		}
		if platform != "" {
			mf.Platform = platform
		}
		if from > 0 {
			fUnix := from
			mf.FromUnix = &fUnix
		}
		if to > 0 {
			tUnix := to
			mf.ToUnix = &tUnix
		}
		ids, err := s.search.RecallMetaFiltered(ctx, s.search.SplitMetaTerms(q), mf)
		if err != nil {
			fail(c, http.StatusInternalServerError, "search_error")
			return
		}
		if len(ids) == 0 {
			c.JSON(http.StatusOK, gin.H{"items": []videoView{}, "total": 0, "page": page, "size": size})
			return
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		where = append(where, "v.id IN ("+ph+")")
		for _, id := range ids {
			args = append(args, id)
		}
	}
	if platform != "" {
		where = append(where, "c.platform = ?")
		args = append(args, platform)
	}
	if from > 0 {
		where = append(where, "v.pub_time >= FROM_UNIXTIME(?)")
		args = append(args, from)
	}
	if to > 0 {
		where = append(where, "v.pub_time <= FROM_UNIXTIME(?)")
		args = append(args, to)
	}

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
		where = append(where, "v.media_status <> 'READY'", "NOT "+activeTask, "NOT "+failedTask, cancelledTask)
	case "ready":
		where = append(where, "v.media_status = 'READY'", "NOT "+activeTask, "NOT "+failedTask)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	sortParam := strings.TrimSpace(c.Query("sort"))
	if q != "" && (sortParam == "" || sortParam == "relevance") {
		s.listVideosByRelevance(c, ctx, q, whereSQL, args, page, size, offset)
		return
	}

	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*)"+db.VideoJoinLeft+whereSQL, args...).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	order := "v.id DESC"
	switch sortParam {
	case "oldest":
		order = "v.id ASC"
	case "updated":
		order = "v.updated_at DESC, v.id DESC"
	case "title":
		order = "v.title ASC, v.id DESC"
	case "published":
		// MySQL sorts NULL as lowest, so DESC places NULL pub_time last while
		// keeping idx_pub_time / idx_creator_pub directly usable without filesort.
		order = "v.pub_time DESC, v.id DESC"
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT "+videoColumns+db.VideoJoinLeft+
			whereSQL+" ORDER BY "+order+" LIMIT ? OFFSET ?",
		append(args, size, offset)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	active, aerr := providers.LoadVisual(ctx, s.cfg)
	items := make([]videoView, 0, size)
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		v.VisualState = computeVisualState(ctx, s.cfg, v.VisualStatus, v.VisualModel, active.Space, aerr == nil)
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

func (s *Server) listVideosByRelevance(
	c *gin.Context,
	ctx context.Context,
	q, whereSQL string,
	args []any,
	page, size int,
	offset int64,
) {
	mrows, err := s.db.QueryContext(ctx,
		"SELECT v.id, v.title, v.part_title, v.tags_json, v.source_url"+db.VideoJoinLeft+whereSQL,
		args...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	var cands []search.MetaCandidate
	for mrows.Next() {
		var (
			mc       search.MetaCandidate
			tagsJSON []byte
		)
		if err := mrows.Scan(&mc.ID, &mc.Title, &mc.PartTitle, &tagsJSON, &mc.SourceURL); err != nil {
			_ = mrows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if len(tagsJSON) > 0 {
			_ = json.Unmarshal(tagsJSON, &mc.Tags)
		}
		cands = append(cands, mc)
	}
	if err := mrows.Err(); err != nil {
		_ = mrows.Close()
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	_ = mrows.Close()

	total := len(cands)
	if total == 0 || offset >= int64(total) {
		c.JSON(http.StatusOK, gin.H{"items": []videoView{}, "total": total, "page": page, "size": size})
		return
	}

	rankedIDs := s.search.RankMetaCandidates(ctx, q, cands)
	end := int(offset) + size
	if end > total {
		end = total
	}
	pageIDs := rankedIDs[int(offset):end]

	ph := strings.TrimSuffix(strings.Repeat("?,", len(pageIDs)), ",")
	pageArgs := make([]any, len(pageIDs))
	for i, id := range pageIDs {
		pageArgs[i] = id
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+videoColumns+db.VideoJoinLeft+" WHERE v.id IN ("+ph+")",
		pageArgs...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	active, aerr := providers.LoadVisual(ctx, s.cfg)
	byID := make(map[uint64]videoView, len(pageIDs))
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		v.VisualState = computeVisualState(ctx, s.cfg, v.VisualStatus, v.VisualModel, active.Space, aerr == nil)
		byID[v.ID] = v
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	items := make([]videoView, 0, len(pageIDs))
	for _, id := range pageIDs {
		if v, ok := byID[id]; ok {
			items = append(items, v)
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

// getCover streams the archived CAS cover through the cookie-authenticated API.
// When ?h={cover_hash} matches the stored SHA-256 digest, the response carries
// Cache-Control: private, max-age=31536000, immutable (DESIGN_v2 §3.2).
func (s *Server) getCover(c *gin.Context) {
	id, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var coverHash []byte
	if err := s.db.QueryRowContext(ctx, "SELECT cover_hash FROM video_item WHERE id = ?", id).Scan(&coverHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	hashHex := cas.EncodeHex(coverHash)
	if hashHex == "" {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	s.streamCASImage(c, hashHex)
}

// getCreatorAvatar streams the archived CAS creator avatar with the same
// content-addressed immutable caching policy as covers.
func (s *Server) getCreatorAvatar(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "bad_creator_id")
		return
	}
	ctx := c.Request.Context()
	var avatarHash []byte
	if err := s.db.QueryRowContext(ctx, "SELECT avatar_hash FROM creator WHERE id = ?", id).Scan(&avatarHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "creator_not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	hashHex := cas.EncodeHex(avatarHash)
	if hashHex == "" {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	s.streamCASImage(c, hashHex)
}

func (s *Server) streamCASImage(c *gin.Context, hashHex string) {
	rc, length, err := s.blob.GetStream(c.Request.Context(), blob.CASKey(hashHex))
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	defer func() { _ = rc.Close() }()

	if qh, ok := blob.NormalizeSHA256Hex(c.Query("h")); ok && qh == hashHex {
		c.Header("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "private, no-cache")
	}
	c.DataFromReader(http.StatusOK, length, "image/webp", rc, nil)
}

func (s *Server) getVideo(c *gin.Context) {
	id, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	row := s.db.QueryRowContext(ctx,
		"SELECT "+videoColumns+db.VideoJoinLeft+" WHERE v.id = ?", id)
	v, err := scanVideo(row)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := s.loadVideoTags(ctx, &v); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	active, aerr := providers.LoadVisual(ctx, s.cfg)
	v.VisualState = computeVisualState(ctx, s.cfg, v.VisualStatus, v.VisualModel, active.Space, aerr == nil)
	c.JSON(http.StatusOK, v)
}

func (s *Server) loadVideoTags(ctx context.Context, v *videoView) error {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT tags_json FROM video_item WHERE id = ?", v.ID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("loadVideoTags: %w", err)
	}
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, &v.Tags)
}

// computeVisualState returns READY, EMPTY, PENDING, or OUTDATED depending on
// whether the item's visual_model still matches the active space (§2.3).
func computeVisualState(ctx context.Context, cfg *db.SysConfig, visualStatus, visualModel, activeSpace string, activeOK bool) string {
	return providers.ResolveVisualState(ctx, cfg, visualStatus, visualModel, activeSpace, activeOK)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanVideo(sc rowScanner) (videoView, error) {
	var (
		v          videoView
		desc       sql.NullString
		pub        sql.NullTime
		coverHash  []byte
		spriteHash []byte
		created    time.Time
		updated    time.Time
	)
	if err := sc.Scan(
		&v.ID, &v.CreatorID, &v.CreatorName, &v.Platform, &v.CreatorSpaceURL,
		&v.IngestMode,
		&v.Title, &v.PartTitle, &desc, &v.DurationSec, &pub,
		&coverHash, &spriteHash, &v.HasVideo, &v.SourceURL,
		&v.MediaStatus, &v.CCStatus, &v.ASRStatus, &v.SpriteStatus, &v.VisualStatus, &v.SummaryStatus,
		&v.NormVersion, &v.VisualModel, &created, &updated, &v.TaskStatus,
	); err != nil {
		return videoView{}, err
	}
	if desc.Valid {
		v.Description = &desc.String
	}
	if pub.Valid {
		s := pub.Time.Format("2006-01-02T15:04:05Z07:00")
		v.PubTime = &s
	}
	v.CoverHash = cas.EncodeHex(coverHash)
	v.SpriteHash = cas.EncodeHex(spriteHash)
	v.CreatedAt = created.Format(time.RFC3339)
	v.UpdatedAt = updated.Format(time.RFC3339)
	return v, nil
}

func int64Query(c *gin.Context, key string) int64 {
	raw := c.Query(key)
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0
	}
	return n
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
