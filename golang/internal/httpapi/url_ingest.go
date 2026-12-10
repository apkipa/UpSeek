package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/search"
	"upseek/internal/tasks"
)

type createdURLResult struct {
	ID          uint64            `json:"id"`
	GroupID     uint64            `json:"group_id"`
	Tasks       map[string]uint64 `json:"tasks"`
	Title       string            `json:"title"`
	DurationSec int               `json:"duration_sec"`
}

type batchURLItemResult struct {
	Index           int    `json:"index"`
	SourceURL       string `json:"source_url"`
	Status          string `json:"status"`
	ID              uint64 `json:"id,omitempty"`
	GroupID         uint64 `json:"group_id,omitempty"`
	Title           string `json:"title,omitempty"`
	ExistingVideoID uint64 `json:"existing_video_id,omitempty"`
	Error           string `json:"error,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

// createFromURL resolves a platform link, archives its metadata and queues the
// stateless FETCH + downstream DAG.
func (s *Server) createFromURL(c *gin.Context, req createVideoRequest) {
	sess := currentSession(c)
	res, status, errCode, errDetail, existingID := s.ingestSingleURL(c.Request.Context(), sess.UserID, req.SourceURL, req.Title)
	if errCode == "already_exists" {
		c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "existing_video_id": existingID})
		return
	}
	if errCode != "" {
		if errDetail != "" {
			c.JSON(status, gin.H{"error": errCode, "detail": errDetail})
			return
		}
		fail(c, status, errCode)
		return
	}
	if res == nil {
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"id":           res.ID,
		"group_id":     res.GroupID,
		"tasks":        res.Tasks,
		"title":        res.Title,
		"duration_sec": res.DurationSec,
	})
}

// createBatchFromURL archives up to previewLimit URL items under one
// ratelimit.ingest check, returning per-item structured statuses so partial
// duplicates or extractor failures never discard succeeded items.
func (s *Server) createBatchFromURL(c *gin.Context, items []createVideoURLItem) {
	ctx := c.Request.Context()
	sess := currentSession(c)
	results := make([]batchURLItemResult, 0, len(items))
	var createdCount, existingCount, failedCount int

	for i, it := range items {
		if ctx.Err() != nil {
			break
		}
		trimmedURL := strings.TrimSpace(it.SourceURL)
		res, _, errCode, errDetail, existingID := s.ingestSingleURL(ctx, sess.UserID, trimmedURL, it.Title)
		switch {
		case errCode == "already_exists":
			existingCount++
			results = append(results, batchURLItemResult{
				Index:           i,
				SourceURL:       trimmedURL,
				Status:          "already_exists",
				ExistingVideoID: existingID,
			})
		case errCode != "":
			failedCount++
			results = append(results, batchURLItemResult{
				Index:     i,
				SourceURL: trimmedURL,
				Status:    "failed",
				Error:     errCode,
				Detail:    errDetail,
			})
		case res != nil:
			createdCount++
			results = append(results, batchURLItemResult{
				Index:     i,
				SourceURL: trimmedURL,
				Status:    "created",
				ID:        res.ID,
				GroupID:   res.GroupID,
				Title:     res.Title,
			})
		}
	}

	httpStatus := http.StatusOK
	if createdCount > 0 {
		httpStatus = http.StatusCreated
	}
	c.JSON(httpStatus, gin.H{
		"results":  results,
		"created":  createdCount,
		"existing": existingCount,
		"failed":   failedCount,
	})
}

func (s *Server) ingestSingleURL(ctx context.Context, userID uint64, rawURL, rawTitle string) (res *createdURLResult, status int, errCode, errDetail string, existingID uint64) {
	sourceURL := strings.TrimSpace(rawURL)
	if sourceURL == "" {
		return nil, http.StatusBadRequest, "source_url_required", "", 0
	}
	if !extractor.IsHTTPURL(sourceURL) {
		return nil, http.StatusBadRequest, "invalid_url", "", 0
	}
	ext := s.extractors.For(sourceURL)
	if ext == nil || ext.Platform() == "other" {
		return nil, http.StatusBadRequest, "unsupported_platform", "", 0
	}

	ids, err := ext.Analyze(sourceURL)
	if err != nil {
		return nil, http.StatusBadRequest, "invalid_url", "", 0
	}
	meta, err := ext.Meta(ctx, ids)
	if err != nil {
		return nil, http.StatusBadGateway, "extractor_error", friendlyExtractorDetail(err), 0
	}

	sourceKey := extractor.SourceKey(ids, meta)
	canonicalURL := ids.CanonicalURL
	if canonicalURL == "" {
		canonicalURL = sourceURL
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}
	defer func() { _ = tx.Rollback() }()

	creatorID, err := upsertCreator(ctx, tx, ext.Platform(), meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL)
	if err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}

	lockKey := fmt.Sprintf("upseek:lock:ingest:%d:%s", creatorID, sourceKey)
	locked, lerr := s.core.SetNX(ctx, lockKey, "1", 30*time.Second).Result()
	if lerr != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}
	if !locked {
		return nil, http.StatusConflict, "ingest_in_progress", "", 0
	}
	defer func() { _ = s.core.Del(context.Background(), lockKey) }()

	// Serialize check-then-insert per creator row so duplicate URL_FETCH submits
	// on the same source_key never race even across lock expiry boundaries.
	var lockedCreator uint64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM creator WHERE id = ? FOR UPDATE", creatorID).Scan(&lockedCreator); err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}
	if sourceKey != "" {
		var dupID uint64
		qerr := tx.QueryRowContext(ctx,
			"SELECT id FROM video_item WHERE source_key = ? AND creator_id = ? ORDER BY id DESC LIMIT 1",
			sourceKey, creatorID).Scan(&dupID)
		if qerr == nil && dupID > 0 {
			_ = tx.Rollback()
			return nil, http.StatusConflict, "already_exists", "", dupID
		}
		if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
			return nil, http.StatusInternalServerError, "db_error", "", 0
		}
	}

	title := strings.TrimSpace(rawTitle)
	if title == "" {
		title = meta.Title
	}

	normalized := db.NormalizeTags(meta.Tags)
	var tags any
	if len(normalized) > 0 {
		raw, err := json.Marshal(normalized)
		if err != nil {
			return nil, http.StatusInternalServerError, "db_error", "", 0
		}
		tags = string(raw)
	}
	var desc any
	if meta.Description != "" {
		desc = meta.Description
	}
	var pub any
	if meta.PubTime != nil {
		pub = meta.PubTime.Format("2006-01-02 15:04:05")
	}

	insRes, err := tx.ExecContext(ctx, `INSERT INTO video_item
		(creator_id, source_key, ingest_mode, created_by, title, part_title,
		 description, tags_json, duration_sec, pub_time, source_url, cc_status)
		VALUES (?, ?, 'URL_FETCH', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		creatorID, sourceKey, userID, title, meta.PartTitle,
		desc, tags, meta.DurationSec, pub, canonicalURL, tasks.TrackPending)
	if err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}
	videoID, err := insRes.LastInsertId()
	if err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}

	groupID, taskIDs, err := tasks.CreateGroup(ctx, tx, uint64(videoID), s.fetchDAGNodes(ctx, extractor.FetchPayload(ids, meta)))
	if err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}
	if ctx.Err() != nil {
		return nil, 0, "", "", 0
	}
	if err := tx.Commit(); err != nil {
		return nil, http.StatusInternalServerError, "db_error", "", 0
	}

	postCtx := context.WithoutCancel(ctx)
	var pubTS int64
	if meta.PubTime != nil {
		pubTS = meta.PubTime.Unix()
	}
	if s.search != nil {
		if err := s.search.IndexMeta(postCtx, uint64(videoID), title, meta.PartTitle, canonicalURL, normalized,
			search.Meta{CreatorID: creatorID, Platform: ids.Platform, PubTS: pubTS}); err != nil {
			slog.Error("index meta after url ingest", "video_id", videoID, "err", err)
		}
	}

	s.dispatchGroup(postCtx, groupID)
	if s.hub != nil {
		s.hub.Publish(uint64(videoID))
	}
	return &createdURLResult{
		ID:          uint64(videoID),
		GroupID:     groupID,
		Tasks:       taskIDs,
		Title:       title,
		DurationSec: meta.DurationSec,
	}, http.StatusCreated, "", "", 0
}

func upsertCreator(ctx context.Context, tx *sql.Tx, platform, uid, name, spaceURL string) (uint64, error) {
	if strings.TrimSpace(uid) == "" {
		uid = name
	}
	if !extractor.IsHTTPURL(spaceURL) {
		spaceURL = ""
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO creator (platform, platform_uid, name, space_url) VALUES (?, ?, ?, ?) "+
			"ON DUPLICATE KEY UPDATE name = VALUES(name), space_url = IF(VALUES(space_url) = '', space_url, VALUES(space_url))",
		platform, uid, name, spaceURL); err != nil {
		return 0, err
	}
	var id uint64
	if err := tx.QueryRowContext(ctx,
		"SELECT id FROM creator WHERE platform = ? AND platform_uid = ?", platform, uid).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}
