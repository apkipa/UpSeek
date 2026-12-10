package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/objgc"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

func extractPayloadMeta(raw []byte) (outKeys []string, dispatchGen int64) {
	if len(raw) == 0 {
		return nil, 0
	}
	var env struct {
		OutKeys     queue.OutKeys `json:"out_keys"`
		DispatchGen int64         `json:"dispatch_gen"`
	}
	_ = json.Unmarshal(raw, &env)
	return env.OutKeys.All(), env.DispatchGen
}

// prepareRetryPayload advances dispatch_gen and strips prior out_keys inside
// the retry transaction so any late TASK_DONE/event/DLQ from an older run is
// fenced out immediately, even before BuildWorkMessage allocates new out_keys.
func prepareRetryPayload(raw []byte) (string, []string, int64) {
	oldKeys, curGen := extractPayloadMeta(raw)
	nextGen := max(curGen, 1) + 1

	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	delete(m, "out_keys")
	m["dispatch_gen"] = nextGen
	cleaned, err := json.Marshal(m)
	if err != nil {
		return `{"dispatch_gen":` + strconv.FormatInt(nextGen, 10) + `}`, oldKeys, curGen
	}
	return string(cleaned), oldKeys, curGen
}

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
	if lerr := tasks.LockVideo(ctx, tx, videoID); lerr != nil && !errors.Is(lerr, tasks.ErrVideoNotFound) {
		_ = tx.Rollback()
		fail(c, http.StatusInternalServerError, "db_error")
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

func (s *Server) tryRetryGroup(ctx context.Context, groupID uint64) ([]uint64, uint64, int, string) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, http.StatusInternalServerError, "db_error"
	}
	defer func() { _ = tx.Rollback() }()

	var videoID uint64
	if qerr := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			return nil, 0, http.StatusNotFound, "not_found"
		}
		return nil, 0, http.StatusInternalServerError, "db_error"
	}
	if lerr := tasks.LockVideo(ctx, tx, videoID); lerr != nil {
		if errors.Is(lerr, tasks.ErrVideoNotFound) {
			return nil, 0, http.StatusNotFound, "not_found"
		}
		return nil, 0, http.StatusInternalServerError, "db_error"
	}
	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		return nil, 0, http.StatusInternalServerError, "db_error"
	}
	if len(members) == 0 {
		return nil, 0, http.StatusNotFound, "not_found"
	}

	var failed []groupMember
	for _, m := range members {
		switch m.Status {
		case tasks.StatusCancelled:
			return nil, 0, http.StatusConflict, "record_cancelled"
		case tasks.StatusFailed:
			failed = append(failed, m)
		}
	}
	if len(failed) == 0 {
		return nil, 0, http.StatusConflict, "no_failed_members"
	}
	var retryable []groupMember
	beingReset := make(map[string]bool, len(failed))
	conflictSet := make(map[string]struct{}, 6)
	for _, m := range failed {
		var head uint64
		if err := tx.QueryRowContext(ctx,
			"SELECT MAX(id) FROM video_task WHERE video_item_id = ? AND task_type = ?", videoID, m.Type).Scan(&head); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, 0, http.StatusInternalServerError, "db_error"
		}
		// Skip individual members superseded by a later single-stage redo/summary run
		// so remaining active-head failures in the same group can still be retried.
		if head != m.ID {
			continue
		}
		retryable = append(retryable, m)
		beingReset[m.Type] = true
		for _, slot := range conflictingSlotsFor(m.Type) {
			conflictSet[slot] = struct{}{}
		}
	}
	if len(retryable) == 0 {
		return nil, 0, http.StatusConflict, "superseded_by_newer_dispatch"
	}

	slots := make([]string, 0, len(conflictSet))
	for slot := range conflictSet {
		slots = append(slots, slot)
	}
	if busy, cerr := tasks.SlotConflict(ctx, tx, videoID, slots); cerr != nil {
		return nil, 0, http.StatusInternalServerError, "db_error"
	} else if busy != "" {
		return nil, 0, http.StatusConflict, "slot_busy"
	}

	reset := make([]uint64, 0, len(retryable))
	resetPending := make([]groupMember, 0, len(retryable))
	type oldGenStop struct {
		id  uint64
		gen int64
	}
	oldStops := make([]oldGenStop, 0, len(retryable))
	for _, m := range retryable {
		status := tasks.StatusPending
		for _, in := range tasks.InputsOf(m.Type) {
			if beingReset[in] {
				status = tasks.StatusWaiting
				break
			}
			var st string
			err := tx.QueryRowContext(ctx,
				"SELECT status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
				groupID, in).Scan(&st)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, 0, http.StatusInternalServerError, "db_error"
			}
			if st != tasks.StatusDone && !tasks.IsTerminal(st) {
				status = tasks.StatusWaiting
				break
			}
		}
		cleanedPayload, oldOutKeys, oldGen := prepareRetryPayload(m.Payload)
		if len(oldOutKeys) > 0 {
			if err := objgc.ExpediteAfter(ctx, tx, objgc.CancelGrace, oldOutKeys...); err != nil {
				return nil, 0, http.StatusInternalServerError, "db_error"
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, payload_json = ?, error_msg = NULL, retry_count = 0, updated_at = NOW(3) WHERE id = ?",
			status, cleanedPayload, m.ID); err != nil {
			return nil, 0, http.StatusInternalServerError, "db_error"
		}
		reset = append(reset, m.ID)
		if oldGen > 0 {
			oldStops = append(oldStops, oldGenStop{id: m.ID, gen: oldGen})
		}
		if status == tasks.StatusPending {
			resetPending = append(resetPending, m)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, 0, http.StatusInternalServerError, "db_error"
	}
	postCtx := context.WithoutCancel(ctx)
	s.live.ClearProgress(postCtx, reset...)
	if s.blob != nil {
		// Ensure any lingering worker from the previous generation sees its
		// generation-scoped stop tombstone; the new generation has its own
		// fresh key path so we never delete an active cancel tombstone.
		for _, os := range oldStops {
			_ = s.blob.PutBytes(postCtx, blob.TmpCancelKey(os.id, os.gen), []byte("1"), "text/plain")
		}
	}
	for _, m := range resetPending {
		s.dispatchSingle(postCtx, groupID, m.ID, videoID, m.Type, 0)
	}
	return reset, videoID, 0, ""
}

func conflictingSlotsFor(taskType string) []string {
	switch taskType {
	case tasks.TypeFetch, tasks.TypeDemux:
		return []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite, tasks.TypeVisual, tasks.TypeSummary}
	case tasks.TypeASR:
		return []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSummary}
	case tasks.TypeSprite:
		return []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeSprite, tasks.TypeSummary}
	case tasks.TypeVisual:
		return []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeVisual}
	case tasks.TypeSummary:
		return []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite, tasks.TypeSummary}
	default:
		return []string{taskType}
	}
}

func (s *Server) retryTaskGroup(c *gin.Context) {
	groupID, ok := s.groupIDParam(c)
	if !ok {
		return
	}
	reset, videoID, code, errCode := s.tryRetryGroup(c.Request.Context(), groupID)
	if code != 0 {
		fail(c, code, errCode)
		return
	}
	if s.hub != nil {
		s.hub.Publish(videoID)
	}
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
	type cancelTarget struct {
		id  uint64
		gen int64
	}
	cancelTargets := make([]cancelTarget, 0, len(nonTerminal))
	for _, m := range nonTerminal {
		stagedKeys, curGen := extractPayloadMeta(m.Payload)
		if len(stagedKeys) > 0 {
			if err := objgc.ExpediteAfter(ctx, tx, objgc.CancelGrace, stagedKeys...); err != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
		}
		cancelTargets = append(cancelTargets, cancelTarget{id: m.ID, gen: curGen})
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	postCtx := context.WithoutCancel(ctx)
	if s.blob != nil {
		for _, ct := range cancelTargets {
			// Cooperative cancellation tombstone scoped to (task_id, dispatch_gen).
			if perr := s.blob.PutBytes(postCtx, blob.TmpCancelKey(ct.id, ct.gen), []byte("1"), "text/plain"); perr != nil {
				slog.Warn("cancel group: write cancel tombstone", "task_id", ct.id, "gen", ct.gen, "err", perr)
			}
		}
	}

	if s.hub != nil {
		s.hub.Publish(videoID)
	}
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "cancelled": n})
}

func (s *Server) deleteTaskGroup(c *gin.Context) {
	groupID, videoID, members, tx, ok := s.openLockedGroup(c)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback() }()
	ctx := c.Request.Context()
	memberIDs := make([]uint64, len(members))
	for i, m := range members {
		if !tasks.IsTerminal(m.Status) {
			fail(c, http.StatusConflict, "record_not_terminal")
			return
		}
		memberIDs[i] = m.ID
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM video_task WHERE group_id = ?", groupID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s.live.DeleteGroup(context.WithoutCancel(ctx), groupID, memberIDs...)
	if s.hub != nil {
		s.hub.Publish(videoID)
	}
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "deleted": len(members)})
}

type cleanupTasksRequest struct {
	Scope       string `json:"scope"`
	VideoItemID uint64 `json:"video_item_id"`
}

func isValidCleanupScope(scope string) bool {
	return scope == "done" || scope == "all"
}

func (s *Server) tryDeleteGroup(ctx context.Context, groupID uint64, onlyDone bool) (int, uint64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var videoID uint64
	if err := tx.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil && !errors.Is(err, tasks.ErrVideoNotFound) {
		return 0, 0, false, err
	}

	members, err := loadGroup(ctx, tx, groupID)
	if err != nil {
		return 0, 0, false, err
	}
	if len(members) == 0 {
		return 0, 0, false, nil
	}

	memberIDs := make([]uint64, len(members))
	for i, m := range members {
		if !tasks.IsTerminal(m.Status) {
			return 0, 0, false, nil
		}
		if onlyDone && m.Status != tasks.StatusDone {
			return 0, 0, false, nil
		}
		memberIDs[i] = m.ID
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM video_task WHERE group_id = ?", groupID); err != nil {
		return 0, 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, false, err
	}
	s.live.DeleteGroup(context.WithoutCancel(ctx), groupID, memberIDs...)
	return len(members), videoID, true, nil
}

func decodeSmallStrictJSON(c *gin.Context, dst any, allowEmpty bool) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return true
		}
		fail(c, http.StatusBadRequest, "invalid_request")
		return false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return false
	}
	if v, exists := probe["video_item_id"]; exists && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		fail(c, http.StatusBadRequest, "invalid_request")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.More() {
		fail(c, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}

// cleanupTasks batch-deletes completed ("done") or all terminal ("all") task
// groups while preserving any group that still has active members.
func (s *Server) cleanupTasks(c *gin.Context) {
	var req cleanupTasksRequest
	if !decodeSmallStrictJSON(c, &req, false) || !isValidCleanupScope(req.Scope) {
		if !c.Writer.Written() {
			fail(c, http.StatusBadRequest, "invalid_request")
		}
		return
	}

	ctx := c.Request.Context()
	onlyDone := req.Scope == "done"
	having := " HAVING SUM(status IN ('WAITING','PENDING','RUNNING')) = 0"
	if onlyDone {
		having += " AND SUM(status <> 'DONE') = 0"
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT group_id FROM video_task WHERE (? = 0 OR video_item_id = ?) GROUP BY group_id"+having+" ORDER BY group_id ASC",
		req.VideoItemID, req.VideoItemID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	var candidates []uint64
	for rows.Next() {
		var gid uint64
		if err := rows.Scan(&gid); err != nil {
			_ = rows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		candidates = append(candidates, gid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	_ = rows.Close()

	var (
		deletedGroups int
		deletedTasks  int
		touchedVideos = make(map[uint64]struct{})
	)
	defer func() {
		if s.hub == nil {
			return
		}
		if len(touchedVideos) > 0 {
			for vid := range touchedVideos {
				s.hub.Publish(vid)
			}
		} else if deletedGroups > 0 {
			s.hub.Publish(0)
		}
	}()

	for _, gid := range candidates {
		n, vid, ok, derr := s.tryDeleteGroup(ctx, gid, onlyDone)
		if derr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if ok {
			deletedGroups++
			deletedTasks += n
			if vid > 0 {
				touchedVideos[vid] = struct{}{}
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"deleted_groups": deletedGroups, "deleted_tasks": deletedTasks})
}

type retryFailedTasksRequest struct {
	VideoItemID uint64 `json:"video_item_id"`
}

// retryFailedTasks batch-retries all retryable failed task groups (optionally
// scoped to a single video_item_id), skipping groups superseded by newer runs.
func (s *Server) retryFailedTasks(c *gin.Context) {
	var req retryFailedTasksRequest
	if !decodeSmallStrictJSON(c, &req, true) {
		return
	}

	ctx := c.Request.Context()
	rows, err := s.db.QueryContext(ctx, `
		SELECT group_id FROM video_task
		WHERE (? = 0 OR video_item_id = ?)
		GROUP BY group_id
		HAVING SUM(status IN ('WAITING','PENDING','RUNNING')) = 0
		   AND SUM(status = 'CANCELLED') = 0
		   AND SUM(status = 'FAILED') > 0
		ORDER BY group_id ASC`,
		req.VideoItemID, req.VideoItemID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	var candidates []uint64
	for rows.Next() {
		var gid uint64
		if err := rows.Scan(&gid); err != nil {
			_ = rows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		candidates = append(candidates, gid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	_ = rows.Close()

	var (
		retriedGroups int
		resetTasks    int
		touchedVideos = make(map[uint64]struct{})
	)
	defer func() {
		if s.hub == nil {
			return
		}
		if len(touchedVideos) > 0 {
			for vid := range touchedVideos {
				s.hub.Publish(vid)
			}
		} else if retriedGroups > 0 {
			s.hub.Publish(0)
		}
	}()

	for _, gid := range candidates {
		reset, vid, code, _ := s.tryRetryGroup(ctx, gid)
		if code == http.StatusInternalServerError {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if code != 0 {
			// Skip superseded or concurrently changed groups gracefully.
			continue
		}
		retriedGroups++
		resetTasks += len(reset)
		if vid > 0 {
			touchedVideos[vid] = struct{}{}
		}
	}
	c.JSON(http.StatusOK, gin.H{"retried_groups": retriedGroups, "reset_tasks": resetTasks})
}
