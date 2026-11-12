package retention

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"upseek/internal/db"
	"upseek/internal/tasks"
)

// Retention windows used when task.retention has no stored value. The
// management API reports them as that key's defaults.
const (
	DefaultDoneDays   = 30
	DefaultFailedDays = 90
)

// Run performs one sweep at startup and then on every tick.
func Run(ctx context.Context, database *db.DB, cfg *db.SysConfig, interval time.Duration) {
	sweep(ctx, database, cfg)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep(ctx, database, cfg)
		}
	}
}

func sweep(ctx context.Context, database *db.DB, cfg *db.SysConfig) {
	doneDays := cfg.Int(ctx, "task.retention", "done_days", DefaultDoneDays)
	failedDays := cfg.Int(ctx, "task.retention", "failed_days", DefaultFailedDays)
	n, err := Cleanup(ctx, database.DB, doneDays, failedDays)
	if err != nil {
		slog.Error("retention sweep", "err", err)
		return
	}
	if n > 0 {
		slog.Info("retention removed groups", "groups", n)
	}
}

type groupAge struct {
	groupID uint64
	lastAt  time.Time
	failed  int
}

// Cleanup drops fully terminal dispatch groups past their retention window, keyed
// by the record's last updated_at (§3.1 ⑧).
func Cleanup(ctx context.Context, db *sql.DB, doneDays, failedDays int) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT group_id, MAX(updated_at) AS last_at,
		SUM(status = 'FAILED') AS failed,
		SUM(status IN ('WAITING','PENDING','RUNNING')) AS active
		FROM video_task GROUP BY group_id`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	now := time.Now()
	var stale []groupAge
	for rows.Next() {
		var (
			g      groupAge
			last   sql.NullTime
			failed sql.NullInt64
			active sql.NullInt64
		)
		if err := rows.Scan(&g.groupID, &last, &failed, &active); err != nil {
			return 0, err
		}
		if !last.Valid || active.Int64 > 0 {
			continue
		}
		days := doneDays
		if failed.Int64 > 0 {
			days = failedDays
			g.failed = int(failed.Int64)
		}
		if days <= 0 || last.Time.Before(now.AddDate(0, 0, -days)) {
			g.lastAt = last.Time
			stale = append(stale, g)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	removed := 0
	for _, g := range stale {
		cutoff := cutoffFor(now, doneDays)
		if g.failed > 0 {
			cutoff = cutoffFor(now, failedDays)
		}
		ok, err := deleteExpiredGroup(ctx, db, g.groupID, cutoff)
		if err != nil {
			return removed, err
		}
		if ok {
			removed++
		}
	}
	return removed, nil
}

func cutoffFor(now time.Time, days int) time.Time {
	if days <= 0 {
		return now
	}
	return now.AddDate(0, 0, -days)
}

// deleteExpiredGroup follows the same video_item -> video_task lock order as
// close/retry/deleteTaskGroup so a concurrent retry cannot revive half a group
// while retention deletes the rest (§3.1 ⑧).
func deleteExpiredGroup(ctx context.Context, db *sql.DB, groupID uint64, cutoff time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var videoID uint64
	if err := tx.QueryRowContext(ctx,
		"SELECT video_item_id FROM video_task WHERE group_id = ? LIMIT 1", groupID).Scan(&videoID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := tasks.LockVideo(ctx, tx, videoID); err != nil && !errors.Is(err, tasks.ErrVideoNotFound) {
		return false, err
	}

	rows, err := tx.QueryContext(ctx,
		"SELECT status, updated_at FROM video_task WHERE group_id = ? FOR UPDATE", groupID)
	if err != nil {
		return false, err
	}
	count := 0
	var latest time.Time
	eligible := true
	for rows.Next() {
		var (
			status string
			upd    time.Time
		)
		if err := rows.Scan(&status, &upd); err != nil {
			_ = rows.Close()
			return false, err
		}
		count++
		if !tasks.IsTerminal(status) {
			eligible = false
		}
		if upd.After(latest) {
			latest = upd
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()

	if count == 0 || !eligible || !latest.Before(cutoff) {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM video_task WHERE group_id = ?", groupID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
