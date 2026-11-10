package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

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

// loadGroup locks every row of one dispatch record.
func loadGroup(ctx context.Context, tx *sql.Tx, groupID uint64) ([]groupMember, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, video_item_id, task_type, status, payload_json FROM video_task WHERE group_id = ? ORDER BY id FOR UPDATE", groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]groupMember, 0, 6)
	for rows.Next() {
		var m groupMember
		if err := rows.Scan(&m.ID, &m.VideoID, &m.Type, &m.Status, &m.Payload); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// retryTaskGroup resets the FAILED members of one record so the dispatcher picks
// them up again. Rows are processed in insertion order, which is upstream first.
func (s *Server) retryTaskGroup(c *gin.Context) {
	groupID, ok := s.groupIDParam(c)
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

	var videoID uint64
	if qerr := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		fail(c, http.StatusNotFound, "not_found")
		return
	}

	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(members) == 0 {
		fail(c, http.StatusNotFound, "not_found")
		return
	}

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

	videoID = members[0].VideoID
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
			"UPDATE video_task SET status = ?, error_msg = NULL, retry_count = retry_count + 1 WHERE id = ?",
			status, m.ID); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		reset = append(reset, m.ID)
	}

	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s.dispatchGroup(ctx, groupID)
	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "reset": reset})
}

// cancelTaskGroup flips every non-terminal member to CANCELLED. Cancelled
// records never revive.
func (s *Server) cancelTaskGroup(c *gin.Context) {
	groupID, ok := s.groupIDParam(c)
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

	var videoID uint64
	if qerr := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		fail(c, http.StatusNotFound, "not_found")
		return
	}

	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(members) == 0 {
		fail(c, http.StatusNotFound, "not_found")
		return
	}

	active := 0
	for _, m := range members {
		if !tasks.IsTerminal(m.Status) {
			active++
		}
	}
	if active == 0 {
		fail(c, http.StatusConflict, "record_already_terminal")
		return
	}

	res, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ? WHERE group_id = ? AND status IN (?, ?, ?)",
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
	// A cancelled upload session must not linger in S3 (§3.1.3⑦).
	for _, m := range members {
		if m.Type != tasks.TypeMedia || m.Status != tasks.StatusRunning || len(m.Payload) == 0 {
			continue
		}
		var p struct {
			Driver   string `json:"driver"`
			UploadID string `json:"upload_id"`
		}
		if json.Unmarshal(m.Payload, &p) != nil || p.Driver != "upload" || p.UploadID == "" {
			continue
		}
		if err := s.blob.AbortMultipart(ctx, s.blob.Tmp, uploadStagingKey(m.VideoID), p.UploadID); err != nil {
			slog.Warn("cancel group: abort multipart", "group_id", groupID, "video_id", m.VideoID, "err", err)
		}
	}

	s.hub.Publish(members[0].VideoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "cancelled": n})
}

// deleteTaskGroup physically removes a fully terminal record. It deliberately
// does not check version stamps: §3.2 lists that dangling-stamp risk as an open
// question of the archive flow rather than a delete precondition.
func (s *Server) deleteTaskGroup(c *gin.Context) {
	groupID, ok := s.groupIDParam(c)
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

	// Take the video lock before the task rows, matching close/retry/cancel;
	// deleting a group is a dispatch decision too, so it must not race a
	// concurrent close that already holds the video lock.
	var videoID uint64
	if qerr := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		fail(c, http.StatusNotFound, "not_found")
		return
	}

	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(members) == 0 {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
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
	s.hub.Publish(members[0].VideoID)
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "deleted": len(members)})
}
