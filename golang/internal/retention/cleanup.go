package retention

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"upseek/internal/db"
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
		ids, err := memberIDs(ctx, db, g.groupID)
		if err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			continue
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM video_task WHERE group_id = ?", g.groupID); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func memberIDs(ctx context.Context, db *sql.DB, groupID uint64) ([]uint64, error) {
	rows, err := db.QueryContext(ctx, "SELECT id FROM video_task WHERE group_id = ?", groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
