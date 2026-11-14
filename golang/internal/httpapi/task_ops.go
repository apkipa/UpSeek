package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/tasks"
)

func (s *Server) groupIDParam(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(c.Param("group_id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_group_id")
		return 0, false
	}
	return id, true
}

type groupMember struct {
	ID      uint64
	VideoID uint64
	Type    string
	Status  string
	Payload []byte
}

func (s *Server) openLockedGroup(c *gin.Context) (uint64, uint64, []groupMember, *sql.Tx, bool) {
	groupID, ok := s.groupIDParam(c)
	if !ok {
		return 0, 0, nil, nil, false
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return 0, 0, nil, nil, false
	}
	var videoID uint64
	if qerr := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); qerr != nil {
		_ = tx.Rollback()
		if errors.Is(qerr, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return 0, 0, nil, nil, false
	}
	if !s.lockVideoOrFail(c, tx, videoID) {
		_ = tx.Rollback()
		return 0, 0, nil, nil, false
	}
	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		_ = tx.Rollback()
		fail(c, http.StatusInternalServerError, "db_error")
		return 0, 0, nil, nil, false
	}
	if len(members) == 0 {
		_ = tx.Rollback()
		fail(c, http.StatusNotFound, "not_found")
		return 0, 0, nil, nil, false
	}
	return groupID, members[0].VideoID, members, tx, true
}

func loadGroup(ctx context.Context, tx *sql.Tx, groupID uint64) ([]groupMember, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, video_item_id, task_type, status, payload_json FROM video_task WHERE group_id = ? ORDER BY id FOR UPDATE", groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]groupMember, 0, 4)
	for rows.Next() {
		var m groupMember
		if err := rows.Scan(&m.ID, &m.VideoID, &m.Type, &m.Status, &m.Payload); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Server) retryTaskGroup(c *gin.Context) {
	groupID, videoID, members, tx, ok := s.openLockedGroup(c)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback() }()
	ctx := c.Request.Context()

	var failed []groupMember
	for _, m := range members {
		switch m.Status {
		case tasks.StatusCancelled:
			fail(c, http.StatusConflict, "record_cancelled")
			return
		case tasks.StatusFailed:
			failed = append(failed, m)
		}
	}
	if len(failed) == 0 {
		fail(c, http.StatusConflict, "no_failed_members")
		return
	}
	for _, m := range failed {
		var head uint64
		if err := tx.QueryRowContext(ctx,
			"SELECT MAX(id) FROM video_task WHERE video_item_id = ? AND task_type = ?", videoID, m.Type).Scan(&head); err != nil && !errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if head != m.ID {
			fail(c, http.StatusConflict, "superseded_by_newer_dispatch")
			return
		}
	}

	reset := make([]uint64, 0, len(failed))
	resetPending := make([]groupMember, 0, len(failed))
	for _, m := range failed {
		status := tasks.StatusPending
		for _, in := range tasks.InputsOf(m.Type) {
			var st string
			err := tx.QueryRowContext(ctx,
				"SELECT status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
				groupID, in).Scan(&st)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			if st != tasks.StatusDone && !tasks.IsTerminal(st) {
				status = tasks.StatusWaiting
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = NULL, retry_count = 0, updated_at = NOW(3) WHERE id = ?",
			status, m.ID); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		reset = append(reset, m.ID)
		if status == tasks.StatusPending {
			resetPending = append(resetPending, m)
		}
	}

	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	postCtx := context.WithoutCancel(ctx)
	if s.blob != nil {
		for _, id := range reset {
			_ = s.blob.Delete(postCtx, blob.TmpCancelKey(id))
		}
	}
	for _, m := range resetPending {
		s.dispatchSingle(postCtx, groupID, m.ID, videoID, m.Type, 0)
	}
	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "reset": reset})
}

func (s *Server) cancelTaskGroup(c *gin.Context) {
	groupID, videoID, members, tx, ok := s.openLockedGroup(c)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback() }()
	ctx := c.Request.Context()

	var nonTerminal []groupMember
	for _, m := range members {
		if !tasks.IsTerminal(m.Status) {
			nonTerminal = append(nonTerminal, m)
		}
	}
	if len(nonTerminal) == 0 {
		fail(c, http.StatusConflict, "record_already_terminal")
		return
	}

	res, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE group_id = ? AND status IN (?, ?, ?)",
		tasks.StatusCancelled, groupID, tasks.StatusWaiting, tasks.StatusPending, tasks.StatusRunning)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	postCtx := context.WithoutCancel(ctx)
	if s.blob != nil {
		for _, m := range nonTerminal {
			// Cooperative cancellation tombstone polled by stateless Workers.
			if perr := s.blob.PutBytes(postCtx, blob.TmpCancelKey(m.ID), []byte("1"), "text/plain"); perr != nil {
				slog.Warn("cancel group: write cancel tombstone", "task_id", m.ID, "err", perr)
			}
		}
	}

	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "cancelled": n})
}

func (s *Server) deleteTaskGroup(c *gin.Context) {
	groupID, videoID, members, tx, ok := s.openLockedGroup(c)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback() }()
	ctx := c.Request.Context()
	for _, m := range members {
		if !tasks.IsTerminal(m.Status) {
			fail(c, http.StatusConflict, "record_not_terminal")
			return
		}
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM video_task WHERE group_id = ?", groupID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "deleted": len(members)})
}
