package pipeline

import (
	"context"
	"log/slog"

	"upseek/internal/db"
	"upseek/internal/orchestrator"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

// RecoverStale fails rows a dead worker left RUNNING. The 24h window matches the
// MQ lease ceiling, so a live lease is never stolen (§3.1.4②). Each row goes
// through the same video-locked failure path as a worker error so its
// descendants are failed instead of waiting forever.
func RecoverStale(ctx context.Context, database *db.DB, orch *orchestrator.Service) {
	rows, err := database.QueryContext(ctx,
		"SELECT id FROM video_task WHERE status = ? AND updated_at < NOW() - INTERVAL 24 HOUR",
		tasks.StatusRunning)
	if err != nil {
		slog.Error("recover stale scan", "err", err)
		return
	}
	var ids []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			slog.Error("recover stale scan row", "err", err)
			break
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		slog.Error("recover stale scan rows", "err", err)
		_ = rows.Close()
		return
	}
	_ = rows.Close()
	for _, id := range ids {
		if err := orch.FailTask(ctx, id, "stale_running"); err != nil {
			slog.Error("recover fail task", "task_id", id, "err", err)
		}
	}
	if len(ids) > 0 {
		slog.Warn("recovered stale running tasks", "tasks", len(ids))
	}
}

// RebuildIndexes re-indexes items whose subtitle index predates the current norm
// version, or every indexed item when the Bleve directory was just created
// (§3.1.4④). Rows are appended as single-node INDEX groups so retry/cancel keep
// working on them like any other record.
func RebuildIndexes(ctx context.Context, database *db.DB, pub queue.Publisher, orch *orchestrator.Service, indexEmpty bool) {
	query := "SELECT v.id, v.creator_id, v.external_id, v.part_id FROM video_item v WHERE v.norm_version > 0 AND v.norm_version <> ?"
	var args []any
	if indexEmpty {
		query = "SELECT v.id, v.creator_id, v.external_id, v.part_id FROM video_item v WHERE v.norm_version > 0"
	} else {
		args = append(args, orchestrator.CurrentNormVersion)
	}
	// A zero version is a verdict ("no subtitles"), not a missing input: those
	// rows still rebuild so norm_version follows the current rule set.
	query += " AND (v.cc_ver IS NOT NULL OR v.asr_ver IS NOT NULL)" +
		" AND NOT EXISTS (SELECT 1 FROM video_task t WHERE t.video_item_id = v.id AND t.status IN (?, ?, ?))"
	args = append(args, tasks.StatusWaiting, tasks.StatusPending, tasks.StatusRunning)

	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Error("rebuild index scan", "err", err)
		return
	}
	type rebuildItem struct {
		id         uint64
		creatorID  uint64
		externalID string
		partID     string
	}
	var items []rebuildItem
	for rows.Next() {
		var it rebuildItem
		if err := rows.Scan(&it.id, &it.creatorID, &it.externalID, &it.partID); err != nil {
			slog.Error("rebuild index scan row", "err", err)
			break
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		slog.Error("rebuild index scan rows", "err", err)
		_ = rows.Close()
		return
	}
	_ = rows.Close()

	queued := 0
	for _, it := range items {
		id := it.id
		groupID, rowIDs, err := appendIndexGroup(ctx, database, id)
		if err != nil {
			slog.Error("rebuild index", "video_id", id, "err", err)
			continue
		}
		taskID := rowIDs[tasks.TypeIndex]
		if taskID == 0 {
			// Another dispatch won the slot between the scan and the group
			// insert; appendIndexGroup reports that as a nil id map.
			continue
		}
		queued++
		if err := pub.PublishWork(ctx, queue.WorkMessage{
			TraceID:     queue.NewTraceID(),
			VideoItemID: id,
			TaskID:      taskID,
			TaskType:    tasks.TypeIndex,
			CreatorID:   it.creatorID,
			ExternalID:  it.externalID,
			PartID:      it.partID,
			Stage:       queue.TagForType(tasks.TypeIndex),
		}); err != nil {
			slog.Error("rebuild index publish", "video_id", id, "err", err)
			if orch != nil {
				if ferr := orch.FailPendingTask(ctx, taskID, publishFailure(err)); ferr != nil {
					slog.Error("rebuild index mark failed", "video_id", id, "err", ferr)
				}
			} else if ferr := tasks.FailIfPending(ctx, database, taskID, publishFailure(err)); ferr != nil {
				slog.Error("rebuild index mark failed", "video_id", id, "err", ferr)
			}
		}
		_ = groupID
	}
	if queued > 0 {
		slog.Info("rebuild index queued", "items", queued)
	}
}

func appendIndexGroup(ctx context.Context, database *db.DB, videoID uint64) (uint64, map[string]uint64, error) {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := tasks.LockVideo(ctx, tx, videoID); err != nil {
		return 0, nil, err
	}
	busy, err := tasks.SlotConflict(ctx, tx, videoID, []string{tasks.TypeIndex})
	if err != nil {
		return 0, nil, err
	}
	if busy != "" {
		return 0, nil, nil
	}
	groupID, ids, err := tasks.CreateGroup(ctx, tx, videoID, []tasks.Node{
		{Type: tasks.TypeIndex, Status: tasks.StatusPending},
	})
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return groupID, ids, nil
}
