package httpapi

import (
	"context"
	"log/slog"

	"upseek/internal/orchestrator"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

// dispatchGroup announces every PENDING member of a dispatch group to the
// worker transport.
func (s *Server) dispatchGroup(ctx context.Context, groupID uint64) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, video_item_id, task_type, retry_count FROM video_task WHERE group_id = ? AND status = ? ORDER BY id ASC",
		groupID, tasks.StatusPending)
	if err != nil {
		slog.Error("dispatch group query", "group_id", groupID, "err", err)
		return
	}
	type job struct {
		id      uint64
		videoID uint64
		task    string
		attempt int
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.videoID, &j.task, &j.attempt); err != nil {
			_ = rows.Close()
			return
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		slog.Error("dispatch group scan", "group_id", groupID, "err", err)
		_ = rows.Close()
		return
	}
	_ = rows.Close()

	for _, j := range jobs {
		s.dispatchSingle(ctx, groupID, j.id, j.videoID, j.task, j.attempt)
	}
}

func (s *Server) dispatchSingle(ctx context.Context, groupID, taskID, videoID uint64, taskType string, attempt int) {
	if s.orch != nil {
		s.orch.DispatchTask(ctx, taskID)
		return
	}
	orchestrator.PublishPending(ctx, s.pub, nil, s.db, queue.WorkMessage{
		VideoItemID: videoID,
		GroupID:     groupID,
		TaskType:    taskType,
		TaskID:      taskID,
		Attempt:     attempt,
	})
}
