package httpapi

import (
	"context"
	"log/slog"

	"upseek/internal/orchestrator"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

// dispatchGroup announces every PENDING member of a record on the queue. Upload
// driven MEDIA rows are skipped: no worker produces them, the client does.
func (s *Server) dispatchGroup(ctx context.Context, groupID uint64) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, video_item_id, task_type, payload_json, retry_count FROM video_task WHERE group_id = ? AND status = ?",
		groupID, tasks.StatusPending)
	if err != nil {
		slog.Error("dispatch group query", "group_id", groupID, "err", err)
		return
	}
	defer func() { _ = rows.Close() }()

	type job struct {
		id      uint64
		videoID uint64
		task    string
		payload []byte
		attempt int
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.videoID, &j.task, &j.payload, &j.attempt); err != nil {
			return
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		slog.Error("dispatch group scan", "group_id", groupID, "err", err)
		return
	}

	var (
		creatorID  uint64
		externalID string
		partID     string
	)
	if len(jobs) > 0 {
		_ = s.db.QueryRowContext(ctx, "SELECT creator_id, external_id, part_id FROM video_item WHERE id = ?", jobs[0].videoID).
			Scan(&creatorID, &externalID, &partID)
	}
	traceID := queue.NewTraceID()

	for _, j := range jobs {
		if tasks.IsUploadMedia(j.task, j.payload) {
			continue
		}
		orchestrator.PublishPending(ctx, s.pub, s.orch, s.db, queue.WorkMessage{
			TraceID:     traceID,
			VideoItemID: j.videoID,
			TaskType:    j.task,
			TaskID:      j.id,
			CreatorID:   creatorID,
			ExternalID:  externalID,
			PartID:      partID,
			Attempt:     j.attempt,
		})
	}
}
