package pipeline

import (
	"context"
	"encoding/json"
	"log/slog"

	"upseek/internal/db"
	"upseek/internal/orchestrator"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

// ReconcilePending republishes every PENDING row at startup: a crash between
// commit and send leaves the row as the authoritative outbox.
func ReconcilePending(ctx context.Context, database *db.DB, pub queue.Publisher, orch *orchestrator.Service) {
	rows, err := database.QueryContext(ctx,
		"SELECT t.id, t.video_item_id, t.task_type, t.payload_json, t.retry_count, "+
			"v.creator_id, v.external_id, v.part_id FROM video_task t "+
			"JOIN video_item v ON v.id = t.video_item_id WHERE t.status = ?", tasks.StatusPending)
	if err != nil {
		slog.Error("reconcile scan", "err", err)
		return
	}
	defer func() { _ = rows.Close() }()

	type job struct {
		id         uint64
		videoID    uint64
		task       string
		payload    []byte
		attempt    int
		creatorID  uint64
		externalID string
		partID     string
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.videoID, &j.task, &j.payload, &j.attempt,
			&j.creatorID, &j.externalID, &j.partID); err != nil {
			return
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		slog.Error("reconcile scan rows", "err", err)
		return
	}

	sent := 0
	for _, j := range jobs {
		if j.task == tasks.TypeMedia {
			var p struct {
				Driver string `json:"driver"`
			}
			if len(j.payload) > 0 && json.Unmarshal(j.payload, &p) == nil && p.Driver == "upload" {
				continue
			}
		}
		if err := pub.PublishWork(ctx, queue.WorkMessage{
			TraceID:     queue.NewTraceID(),
			VideoItemID: j.videoID,
			TaskID:      j.id,
			TaskType:    j.task,
			CreatorID:   j.creatorID,
			ExternalID:  j.externalID,
			PartID:      j.partID,
			Stage:       queue.TagForType(j.task),
			Attempt:     j.attempt,
		}); err != nil {
			slog.Error("reconcile publish", "task_id", j.id, "err", err)
			if orch != nil {
				if ferr := orch.FailPendingTask(ctx, j.id, publishFailure(err)); ferr != nil {
					slog.Error("reconcile mark failed", "task_id", j.id, "err", ferr)
				}
			} else if ferr := tasks.FailIfPending(ctx, database, j.id, publishFailure(err)); ferr != nil {
				slog.Error("reconcile mark failed", "task_id", j.id, "err", ferr)
			}
			continue
		}
		sent++
	}
	if sent > 0 {
		slog.Info("reconcile republished", "tasks", sent)
	}
}

// publishFailure keeps error_msg readable while preserving the cause; it
// mirrors the dispatch helper so startup reconciliation leaves the same trace.
func publishFailure(err error) string {
	msg := "publish_failed: " + err.Error()
	if len(msg) > 480 {
		msg = msg[:480]
	}
	return msg
}
