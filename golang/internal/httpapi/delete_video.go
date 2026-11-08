package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"upseek/internal/db"
	"upseek/internal/tasks"
)

// deleteVideo archives an item away: Bleve docs, Qdrant points, S3 objects and
// finally the MySQL rows, all in the documented order.
func (s *Server) deleteVideo(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	// Hold the video_item lock across the whole teardown so a concurrent redo or
	// ingest cannot add a task after the in-flight check (DESIGN_v2 §3.1: every
	// dispatch decision is serialized by this row lock).
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		if errors.Is(err, tasks.ErrVideoNotFound) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}

	var active int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM video_task
		WHERE video_item_id = ? AND status IN (?, ?, ?)`,
		videoID, tasks.StatusWaiting, tasks.StatusPending, tasks.StatusRunning).Scan(&active); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if active > 0 {
		fail(c, http.StatusConflict, "tasks_in_flight")
		return
	}

	if err := s.search.RemoveVideo(ctx, videoID); err != nil {
		fail(c, http.StatusBadGateway, "index_error")
		return
	}
	if err := s.visual.RemoveVideo(ctx, videoID); err != nil {
		fail(c, http.StatusBadGateway, "vector_error")
		return
	}
	for _, spec := range []struct{ bucket, prefix string }{
		{s.blob.Perm, fmt.Sprintf("media/%d/", videoID)},
		{s.blob.Tmp, fmt.Sprintf("items/%d/", videoID)},
	} {
		if err := s.blob.AbortMultipartUploads(ctx, spec.bucket, spec.prefix); err != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
	}
	for _, spec := range []struct{ bucket, prefix string }{
		{s.blob.Perm, fmt.Sprintf("covers/%d.", videoID)},
		{s.blob.Perm, fmt.Sprintf("media/%d/", videoID)},
		{s.blob.Perm, fmt.Sprintf("content/%d/", videoID)},
		{s.blob.Tmp, fmt.Sprintf("items/%d/", videoID)},
	} {
		if err := s.blob.DeletePrefix(ctx, spec.bucket, spec.prefix); err != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
	}

	if err := db.DeleteVideoTags(ctx, tx, videoID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM video_task WHERE video_item_id = ?", videoID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM video_item WHERE id = ?", videoID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": videoID})
}
