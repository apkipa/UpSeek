package orchestrator

import (
	"context"
	"log/slog"
	"time"

	"upseek/internal/tasks"
)

// RunRecoverStale periodically sweeps RUNNING rows left behind by dead workers.
func (s *Service) RunRecoverStale(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RecoverStale(ctx)
		}
	}
}

// ResetInProcessRunning resets any leftover RUNNING rows back to PENDING at
// startup in single-process in-memory mode, where no worker survives restart.
func (s *Service) ResetInProcessRunning(ctx context.Context) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE status = ?",
		tasks.StatusPending, tasks.StatusRunning)
	if err != nil {
		slog.Error("reset in-process running tasks", "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		slog.Info("reset leftover in-process running tasks", "tasks", n)
	}
}

// RecoverStale fails rows a dead worker left RUNNING beyond the 24h ceiling,
// propagating failure to WAITING descendants under LockVideo.
func (s *Service) RecoverStale(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx,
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
		if err := s.FailTask(ctx, id, "stale_running"); err != nil {
			slog.Error("recover fail task", "task_id", id, "err", err)
		}
	}
	if len(ids) > 0 {
		slog.Warn("recovered stale running tasks", "tasks", len(ids))
	}
}

// ReconcilePending republishes every PENDING row at Master startup so a crash
// between transaction commit and broker send self-heals.
func (s *Service) ReconcilePending(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM video_task WHERE status = ? ORDER BY id ASC",
		tasks.StatusPending)
	if err != nil {
		slog.Error("reconcile scan", "err", err)
		return
	}
	var ids []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		slog.Error("reconcile scan rows", "err", err)
		_ = rows.Close()
		return
	}
	_ = rows.Close()

	sent := 0
	for _, id := range ids {
		if s.DispatchTask(ctx, id) {
			sent++
		}
	}
	if sent > 0 {
		slog.Info("reconcile republished", "tasks", sent)
	}
}
