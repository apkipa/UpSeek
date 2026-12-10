// Package objgc implements business-decoupled, lock-free asynchronous S3 object
// garbage collection backed by obj_gc_queue (DESIGN_v2 §3.1, §6.1).
//
// Because every persisted asset uses an unshared immutable key with a random
// version token, objgc has zero knowledge of video_item, creator, or video_task:
//   1. Stage pre-enqueues newly allocated keys with a +48h safety deadline before
//      any bytes are written to S3, preventing leaked orphans on crash/cancel.
//   2. ExtendStaged extends an already-staged deadline via UPDATE-only SQL so a
//      slow resume/sign-parts request can never resurrect a disarmed live key.
//   3. Disarm / DisarmStaged removes the staged entry inside the same MySQL
//      transaction that commits the new *_key pointer, interlocking cleanly with
//      SweepOnce's row lock (DisarmStaged enforces RowsAffected > 0 so a commit
//      never succeeds after SweepOnce already reaped the object).
//   4. RetireReplaced schedules superseded old_key values with a +5m reader grace.
//   5. Expedite / ExpediteAfter pull only still-staged rows forward without ever
//      re-inserting a live disarmed key.
//   6. EnqueuePrefix schedules S3 directory prefixes (e.g. videos/{id}/) for deletion.
package objgc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"upseek/internal/blob"
	"upseek/internal/metrics"
)

const (
	// StageGrace protects pre-allocated upload and worker output keys while a
	// session or compute stage is in flight (48h > 24h RecoverStale ceiling).
	StageGrace = 48 * time.Hour

	// CancelGrace delays sweeping staged keys of a cancelled/failed worker long
	// enough (1h > 30m HTTP media transfer timeout) for any uninterruptible write
	// to exit before GC removes the obj_gc_queue row.
	CancelGrace = 1 * time.Hour

	// RetireGrace delays deleting replaced *_key objects briefly so any concurrent
	// reader already holding a presigned URL to the previous object finishes cleanly.
	RetireGrace = 5 * time.Minute

	// sweepErrorBackoff defers a persistently failing target so it cannot
	// head-of-line block healthy targets queued behind it.
	sweepErrorBackoff = 5 * time.Minute
)

// ErrNotStaged is returned by DisarmStaged when a key expected to be protected
// in obj_gc_queue has already been reaped by GC (0 rows deleted).
var ErrNotStaged = errors.New("objgc: target not staged or already reaped")

// Execer is satisfied by *sql.DB and *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func uniqueSorted(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// Stage pre-enqueues newly allocated object keys with a deferred safety deadline.
// Existing deadlines are only extended (never shortened). Only call Stage when
// allocating a fresh key that has never been committed; use ExtendStaged to
// refresh an active lease without risking resurrection of a disarmed live key.
func Stage(ctx context.Context, exec Execer, delay time.Duration, keys ...string) error {
	if exec == nil {
		return nil
	}
	if delay <= 0 {
		delay = StageGrace
	}
	sec := max(int64(1), int64(delay/time.Second))
	for _, k := range uniqueSorted(keys) {
		if _, err := exec.ExecContext(ctx,
			"INSERT INTO obj_gc_queue (target, is_prefix, review_after) "+
				"VALUES (?, 0, DATE_ADD(NOW(3), INTERVAL ? SECOND)) "+
				"ON DUPLICATE KEY UPDATE is_prefix = 0, review_after = GREATEST(review_after, VALUES(review_after))",
			k, sec,
		); err != nil {
			return fmt.Errorf("objgc: stage %s: %w", k, err)
		}
	}
	return nil
}

// ExtendStaged extends review_after for keys that are still staged in
// obj_gc_queue. Unlike Stage, it uses UPDATE-only SQL and is a guaranteed no-op
// once a key has been disarmed and committed.
func ExtendStaged(ctx context.Context, exec Execer, delay time.Duration, keys ...string) error {
	if exec == nil {
		return nil
	}
	if delay <= 0 {
		delay = StageGrace
	}
	sec := max(int64(1), int64(delay/time.Second))
	for _, k := range uniqueSorted(keys) {
		if _, err := exec.ExecContext(ctx,
			"UPDATE obj_gc_queue SET review_after = GREATEST(review_after, DATE_ADD(NOW(3), INTERVAL ? SECOND)) "+
				"WHERE target = ? AND is_prefix = 0",
			sec, k,
		); err != nil {
			return fmt.Errorf("objgc: extend %s: %w", k, err)
		}
	}
	return nil
}

// Disarm cancels the pre-staged GC entry inside the commit transaction that
// persists the key into video_item or creator.
func Disarm(ctx context.Context, exec Execer, keys ...string) error {
	if exec == nil {
		return nil
	}
	for _, k := range uniqueSorted(keys) {
		if _, err := exec.ExecContext(ctx,
			"DELETE FROM obj_gc_queue WHERE target = ? AND is_prefix = 0",
			k,
		); err != nil {
			return fmt.Errorf("objgc: disarm %s: %w", k, err)
		}
	}
	return nil
}

// DisarmStaged removes pre-staged GC entries inside the commit transaction and
// verifies every key was still present in obj_gc_queue. If SweepOnce already
// won the FOR UPDATE lock and deleted the S3 object, RowsAffected is 0 and
// DisarmStaged returns ErrNotStaged so the caller rolls back instead of
// committing a dangling pointer.
func DisarmStaged(ctx context.Context, exec Execer, keys ...string) error {
	if exec == nil {
		return nil
	}
	for _, k := range uniqueSorted(keys) {
		res, err := exec.ExecContext(ctx,
			"DELETE FROM obj_gc_queue WHERE target = ? AND is_prefix = 0",
			k,
		)
		if err != nil {
			return fmt.Errorf("objgc: disarm %s: %w", k, err)
		}
		if res != nil {
			n, rerr := res.RowsAffected()
			if rerr == nil && n == 0 {
				return fmt.Errorf("%w: %s", ErrNotStaged, k)
			}
		}
	}
	return nil
}

// Expedite pulls an already-staged key's review_after back to NOW(3) without
// inserting a row if the key was already disarmed & committed.
func Expedite(ctx context.Context, exec Execer, keys ...string) error {
	return ExpediteAfter(ctx, exec, 0, keys...)
}

// ExpediteAfter pulls an already-staged key's review_after down to at most
// NOW(3)+delay without inserting a row if the key was already disarmed & committed.
func ExpediteAfter(ctx context.Context, exec Execer, delay time.Duration, keys ...string) error {
	if exec == nil {
		return nil
	}
	if delay <= 0 {
		for _, k := range uniqueSorted(keys) {
			if _, err := exec.ExecContext(ctx,
				"UPDATE obj_gc_queue SET review_after = NOW(3) WHERE target = ? AND is_prefix = 0",
				k,
			); err != nil {
				return fmt.Errorf("objgc: expedite %s: %w", k, err)
			}
		}
		return nil
	}
	sec := int64(delay / time.Second)
	for _, k := range uniqueSorted(keys) {
		if _, err := exec.ExecContext(ctx,
			"UPDATE obj_gc_queue SET review_after = LEAST(review_after, DATE_ADD(NOW(3), INTERVAL ? SECOND)) WHERE target = ? AND is_prefix = 0",
			sec, k,
		); err != nil {
			return fmt.Errorf("objgc: expedite %s: %w", k, err)
		}
	}
	return nil
}

// RetireReplaced schedules oldKey for deletion after grace when oldKey is
// non-empty and differs from newKey.
func RetireReplaced(ctx context.Context, exec Execer, grace time.Duration, oldKey, newKey string) error {
	oldKey = strings.TrimSpace(oldKey)
	newKey = strings.TrimSpace(newKey)
	if exec == nil || oldKey == "" || oldKey == newKey {
		return nil
	}
	if grace < 0 {
		grace = 0
	}
	sec := int64(grace / time.Second)
	if _, err := exec.ExecContext(ctx,
		"INSERT INTO obj_gc_queue (target, is_prefix, review_after) "+
			"VALUES (?, 0, DATE_ADD(NOW(3), INTERVAL ? SECOND)) "+
			"ON DUPLICATE KEY UPDATE is_prefix = 0, review_after = VALUES(review_after)",
		oldKey, sec,
	); err != nil {
		return fmt.Errorf("objgc: retire %s: %w", oldKey, err)
	}
	return nil
}

// EnqueuePrefix schedules S3 directory prefixes (e.g. "videos/42/") for deletion.
func EnqueuePrefix(ctx context.Context, exec Execer, delay time.Duration, prefixes ...string) error {
	if exec == nil {
		return nil
	}
	if delay < 0 {
		delay = 0
	}
	sec := int64(delay / time.Second)
	for _, p := range uniqueSorted(prefixes) {
		if !strings.HasSuffix(p, "/") {
			p += "/"
		}
		if _, err := exec.ExecContext(ctx,
			"INSERT INTO obj_gc_queue (target, is_prefix, review_after) "+
				"VALUES (?, 1, DATE_ADD(NOW(3), INTERVAL ? SECOND)) "+
				"ON DUPLICATE KEY UPDATE is_prefix = 1, review_after = VALUES(review_after)",
			p, sec,
		); err != nil {
			return fmt.Errorf("objgc: enqueue prefix %s: %w", p, err)
		}
	}
	return nil
}

// RunGC periodically drains due entries from obj_gc_queue.
func RunGC(ctx context.Context, db *sql.DB, blobs *blob.Client, interval time.Duration) {
	if interval <= 0 {
		interval = 1 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			deleted, err := SweepOnce(ctx, db, blobs, 100)
			if err != nil {
				slog.Error("object gc sweep had errors", "deleted", deleted, "err", err)
			} else if deleted > 0 {
				slog.Info("object gc swept", "deleted", deleted)
			}
		}
	}
}

// SweepOnce processes up to batchSize due targets in obj_gc_queue. Each row is
// locked FOR UPDATE in its own short transaction so a concurrent DisarmStaged on
// the same primary key never races with physical S3 deletion. A persistent error
// on one target defers that target's review_after and continues sweeping the
// rest of the batch so a poison entry never head-of-line blocks GC.
func SweepOnce(ctx context.Context, db *sql.DB, blobs *blob.Client, batchSize int) (int, error) {
	if batchSize <= 0 {
		batchSize = 100
	}
	rows, err := db.QueryContext(ctx,
		"SELECT target FROM obj_gc_queue WHERE review_after <= NOW(3) ORDER BY review_after ASC LIMIT ?",
		batchSize,
	)
	if err != nil {
		return 0, err
	}
	var targets []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if t != "" {
			targets = append(targets, t)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	deleted := 0
	var firstErr error
	for _, target := range targets {
		if ctx.Err() != nil {
			return deleted, ctx.Err()
		}
		ok, rerr := reapOne(ctx, db, blobs, target)
		if rerr != nil {
			metrics.AddObjGcSwept("error", 1)
			slog.Warn("object gc reap target failed, deferring", "target", target, "err", rerr)
			if firstErr == nil {
				firstErr = rerr
			}
			deferTarget(ctx, db, target, sweepErrorBackoff)
			continue
		}
		if ok {
			deleted++
			metrics.AddObjGcSwept("deleted", 1)
		}
	}
	return deleted, firstErr
}

func deferTarget(ctx context.Context, db *sql.DB, target string, backoff time.Duration) {
	if db == nil || target == "" {
		return
	}
	sec := max(int64(1), int64(backoff/time.Second))
	_, _ = db.ExecContext(ctx,
		"UPDATE obj_gc_queue SET review_after = GREATEST(review_after, DATE_ADD(NOW(3), INTERVAL ? SECOND)) WHERE target = ?",
		sec, target,
	)
}

func reapOne(ctx context.Context, db *sql.DB, blobs *blob.Client, target string) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		isPrefix bool
		due      bool
	)
	err = tx.QueryRowContext(ctx,
		"SELECT is_prefix <> 0, review_after <= NOW(3) FROM obj_gc_queue WHERE target = ? FOR UPDATE SKIP LOCKED",
		target,
	).Scan(&isPrefix, &due)
	if errors.Is(err, sql.ErrNoRows) || !due {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if blobs != nil {
		_ = blobs.AbortMultipartUploads(ctx, target)
		if isPrefix {
			if derr := blobs.DeletePrefix(ctx, target); derr != nil && !blob.IsNotFound(derr) {
				return false, derr
			}
		} else {
			if derr := blobs.Delete(ctx, target); derr != nil && !blob.IsNotFound(derr) {
				return false, derr
			}
		}
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM obj_gc_queue WHERE target = ?", target); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
