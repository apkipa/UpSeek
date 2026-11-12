package pipeline

import (
	"context"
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
		if tasks.IsUploadMedia(j.task, j.payload) {
			continue
		}
		if orchestrator.PublishPending(ctx, pub, orch, database, queue.WorkMessage{
			VideoItemID: j.videoID,
			TaskID:      j.id,
			TaskType:    j.task,
			CreatorID:   j.creatorID,
			ExternalID:  j.externalID,
			PartID:      j.partID,
			Attempt:     j.attempt,
		}) {
			sent++
		}
	}
	if sent > 0 {
		slog.Info("reconcile republished", "tasks", sent)
	}
}
