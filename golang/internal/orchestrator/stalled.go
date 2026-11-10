package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"upseek/internal/tasks"
)

// FailStalledMedia fails upload MEDIA rows whose transfer has not moved for an
// hour. URL_FETCH rows have no client heartbeat and are covered by the 24h
// stale-running sweep instead; applying this 1h rule to them would abort a
// legitimately long platform download. Each row is re-checked under the
// video_item row lock and its downstream members are failed in the same record
// (DESIGN_v2 `3.1⑤, `3.2).
func (s *Service) FailStalledMedia(ctx context.Context) ([]uint64, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM video_task WHERE task_type = ? AND status = ? "+
			"AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload_json, '$.driver')), '') = 'upload' "+
			"AND updated_at < NOW() - INTERVAL 1 HOUR",
		tasks.TypeMedia, tasks.StatusRunning)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	failed := make([]uint64, 0, len(ids))
	for _, id := range ids {
		videoID, ok, err := s.failStalledMedia(ctx, id)
		if err != nil || !ok {
			continue
		}
		failed = append(failed, videoID)
	}
	return failed, nil
}

func (s *Service) failStalledMedia(ctx context.Context, id uint64) (uint64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var videoID uint64
	err = tx.QueryRowContext(ctx,
		"SELECT video_item_id FROM video_task WHERE id = ? AND status = ?",
		id, tasks.StatusRunning).Scan(&videoID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	// Take the video lock before re-reading the task row: every close/retry/
	// cancel transaction uses this order, so a concurrent heartbeat cannot
	// deadlock against them.
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		return 0, false, err
	}
	var (
		groupID  uint64
		taskType string
		payload  []byte
		stale    bool
	)
	err = tx.QueryRowContext(ctx,
		"SELECT group_id, task_type, payload_json, updated_at < NOW() - INTERVAL 1 HOUR "+
			"FROM video_task WHERE id = ? AND status = ? FOR UPDATE",
		id, tasks.StatusRunning).Scan(&groupID, &taskType, &payload, &stale)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !stale {
		return 0, false, nil
	}

	reason := "UPLOAD_ABORT"
	var p struct {
		Driver   string `json:"driver"`
		UploadID string `json:"upload_id"`
	}
	_ = json.Unmarshal(payload, &p)
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
		tasks.StatusFailed, reason, id); err != nil {
		return 0, false, err
	}
	if err := s.failDescendants(ctx, tx, &tasks.Row{ID: id, VideoItemID: videoID, GroupID: groupID, Type: taskType}); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	// The abandoned browser session must not keep an S3 multipart upload alive;
	// cancel does the same after its transaction commits (§3.1⑦).
	if p.Driver == "upload" && p.UploadID != "" && s.blob != nil {
		_ = s.blob.AbortMultipart(ctx, s.blob.Tmp, fmt.Sprintf("items/%d/upload.m4s", videoID), p.UploadID)
	}
	return videoID, true, nil
}
