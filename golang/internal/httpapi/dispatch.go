package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"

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
		if j.task == tasks.TypeMedia {
			var p struct {
				Driver string `json:"driver"`
			}
			if len(j.payload) > 0 && json.Unmarshal(j.payload, &p) == nil && p.Driver == "upload" {
				continue
			}
		}
		if err := s.pub.PublishWork(ctx, queue.WorkMessage{
			TraceID:     traceID,
			VideoItemID: j.videoID,
			TaskType:    j.task,
			TaskID:      j.id,
			CreatorID:   creatorID,
			ExternalID:  externalID,
			PartID:      partID,
			Stage:       queue.TagForType(j.task),
			Attempt:     j.attempt,
		}); err != nil {
			slog.Error("dispatch publish", "group_id", groupID, "task_id", j.id, "err", err)
			if s.orch != nil {
				if ferr := s.orch.FailPendingTask(ctx, j.id, publishFailure(err)); ferr != nil {
					slog.Error("dispatch mark failed", "group_id", groupID, "task_id", j.id, "err", ferr)
				}
			} else if ferr := tasks.FailIfPending(ctx, s.db, j.id, publishFailure(err)); ferr != nil {
				slog.Error("dispatch mark failed", "group_id", groupID, "task_id", j.id, "err", ferr)
			}
		}
	}
}

// publishFailure keeps error_msg readable while preserving the cause.
func publishFailure(err error) string {
	msg := "publish_failed: " + err.Error()
	if len(msg) > 480 {
		msg = msg[:480]
	}
	return msg
}
