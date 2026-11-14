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
	"github.com/go-sql-driver/mysql"

	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/search"
	"upseek/internal/tasks"
)

// createFromURL resolves a platform link, archives its metadata and queues the
// stateless FETCH + downstream DAG.
func (s *Server) createFromURL(c *gin.Context, req createVideoRequest) {
	ctx := c.Request.Context()
	sourceURL := strings.TrimSpace(req.SourceURL)
	if sourceURL == "" {
		fail(c, http.StatusBadRequest, "source_url_required")
		return
	}
	if !extractor.IsHTTPURL(sourceURL) {
		fail(c, http.StatusBadRequest, "invalid_url")
		return
	}
	ext := s.extractors.For(sourceURL)
	if ext == nil || ext.Platform() == "other" {
		fail(c, http.StatusBadRequest, "unsupported_platform")
		return
	}

	ids, err := ext.Analyze(sourceURL)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_url")
		return
	}
	meta, err := ext.Meta(ctx, ids)
	if err != nil {
		fail(c, http.StatusBadGateway, "extractor_error")
		return
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	creatorID, err := upsertCreator(ctx, tx, ext.Platform(), meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	lockKey := fmt.Sprintf("upseek:lock:ingest:%d:%s:%s", creatorID, ids.ExternalID, meta.PartID)
	locked, lerr := s.core.SetNX(ctx, lockKey, "1", 30*time.Second).Result()
	if lerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if !locked {
		fail(c, http.StatusConflict, "ingest_in_progress")
		return
	}
	defer func() { _ = s.core.Del(context.Background(), lockKey) }()

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = meta.Title
	}
	partID := meta.PartID
	if partID == "" {
		partID = ids.ExternalID
	}

	normalized := db.NormalizeTags(meta.Tags)
	var tags any
	if len(normalized) > 0 {
		raw, err := json.Marshal(normalized)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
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

	sess := currentSession(c)
	res, err := tx.ExecContext(ctx, `INSERT INTO video_item
		(creator_id, external_id, part_id, page_no, ingest_mode, created_by, title, part_title,
		 description, tags_json, duration_sec, pub_time, source_url, cc_status)
		VALUES (?, ?, ?, ?, 'URL_FETCH', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		creatorID, ids.ExternalID, partID, ids.PageNo, sess.UserID, title, meta.PartTitle,
		desc, tags, meta.DurationSec, pub, sourceURL, tasks.TrackPending)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			_ = tx.Rollback()
			existingID, _ := s.findVideoByCreatorExtPart(ctx, creatorID, ids.ExternalID, partID)
			if existingID > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "existing_video_id": existingID})
			} else {
				fail(c, http.StatusConflict, "already_exists")
			}
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	videoID, err := res.LastInsertId()
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	groupID, taskIDs, err := tasks.CreateGroup(ctx, tx, uint64(videoID), s.fetchDAGNodes(ctx, map[string]any{
		"platform": ext.Platform(),
		"bvid":     ids.ExternalID,
		"cid":      meta.PartID,
		"page_no":  ids.PageNo,
	}))
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if ctx.Err() != nil {
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	var pubTS int64
	if meta.PubTime != nil {
		pubTS = meta.PubTime.Unix()
	}
	if s.search != nil {
		if err := s.search.IndexMeta(uint64(videoID), title, meta.PartTitle, normalized,
			search.Meta{CreatorID: creatorID, Platform: ids.Platform, PubTS: pubTS}); err != nil {
			slog.Error("index meta after url ingest", "video_id", videoID, "err", err)
		}
	}

	postCtx := context.WithoutCancel(ctx)
	s.dispatchGroup(postCtx, groupID)
	if s.hub != nil {
		s.hub.Publish(uint64(videoID))
	}
	c.JSON(http.StatusCreated, gin.H{
		"id":           videoID,
		"group_id":     groupID,
		"tasks":        taskIDs,
		"title":        title,
		"duration_sec": meta.DurationSec,
	})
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
