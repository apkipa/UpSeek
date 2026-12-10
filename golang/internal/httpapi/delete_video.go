package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/objgc"
	"upseek/internal/tasks"
)

// deleteVideo removes a video item from Elasticsearch, Qdrant, and MySQL, enqueueing
// videos/{video_id}/ (and any FILE_UPLOAD uploads/{uuid}.{ext} key) onto
// obj_gc_queue for lock-free asynchronous S3 deletion (DESIGN_v2 §3.1).
func (s *Server) deleteVideo(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if !s.lockVideoOrFail(c, tx, videoID) {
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

	var (
		videoKey    string
		visualModel string
	)
	if err := tx.QueryRowContext(ctx,
		"SELECT video_key, visual_model FROM video_item WHERE id = ?",
		videoID).Scan(&videoKey, &visualModel); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	vidPrefix := blob.VideoPrefix(videoID)
	if err := objgc.EnqueuePrefix(ctx, tx, objgc.RetireGrace, vidPrefix); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if videoKey != "" && !strings.HasPrefix(videoKey, vidPrefix) {
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, videoKey, ""); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}

	groupTasks := make(map[uint64][]uint64)
	trows, terr := tx.QueryContext(ctx, "SELECT group_id, id FROM video_task WHERE video_item_id = ?", videoID)
	if terr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	for trows.Next() {
		var gid, tid uint64
		if err := trows.Scan(&gid, &tid); err != nil {
			_ = trows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		groupTasks[gid] = append(groupTasks[gid], tid)
	}
	if err := trows.Err(); err != nil {
		_ = trows.Close()
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	_ = trows.Close()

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

	postCtx := context.WithoutCancel(ctx)
	for gid, tids := range groupTasks {
		s.live.DeleteGroup(postCtx, gid, tids...)
	}
	if s.search != nil {
		if err := s.search.RemoveVideo(postCtx, videoID); err != nil {
			slog.Warn("deleteVideo remove es docs", "video_id", videoID, "err", err)
		}
	}
	if s.visual != nil {
		if err := s.visual.RemoveVideo(postCtx, videoID, visualModel); err != nil {
			slog.Warn("deleteVideo remove qdrant points", "video_id", videoID, "err", err)
		}
	}
	if s.hub != nil {
		s.hub.Publish(videoID)
	}
	c.JSON(http.StatusOK, gin.H{"deleted": videoID})
}
