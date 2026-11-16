// Package cas manages global SHA-256 content-addressed blobs and event-driven
// online garbage collection without reference counters (DESIGN_v2 §3.1).
package cas

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"upseek/internal/blob"
)

const (
	// DefaultPromoteGrace protects freshly promoted or instant-upload blobs while
	// their referencing transaction is still in flight.
	DefaultPromoteGrace = 30 * time.Minute
	// DefaultReplaceGrace delays reaping replaced/deleted blobs briefly so any
	// concurrent reader already holding the old hash completes cleanly.
	DefaultReplaceGrace = 2 * time.Minute
)

// ErrDigestMismatch indicates that a staged object's actual SHA-256 does not
// match the expected digest.
var ErrDigestMismatch = errors.New("cas: sha256 digest mismatch")

// Execer is satisfied by *sql.DB and *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// DecodeHex normalizes and decodes a 64-character SHA-256 hex digest into a
// 32-byte slice suitable for BINARY(32) columns. An empty string yields nil.
func DecodeHex(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	norm, ok := blob.NormalizeSHA256Hex(s)
	if !ok {
		return nil, fmt.Errorf("cas: invalid sha256 hex %q", s)
	}
	raw, err := hex.DecodeString(norm)
	if err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("cas: decode sha256 %q: %w", s, err)
	}
	return raw, nil
}

// EncodeHex formats a 32-byte BINARY(32) digest as lowercase 64-char hex, or
// returns "" when b is empty/invalid.
func EncodeHex(b []byte) string {
	if len(b) != 32 {
		return ""
	}
	return hex.EncodeToString(b)
}

// EqualHash reports whether two BINARY(32) slices represent the same digest.
func EqualHash(a, b []byte) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return len(a) == 32 && len(b) == 32 && bytes.Equal(a, b)
}

// EnqueueGC schedules non-empty 32-byte digests for online reference review.
// When an entry already exists, review_after is pushed out if the new deadline
// is later so an active promotion grace window is never shortened.
func EnqueueGC(ctx context.Context, exec Execer, delay time.Duration, hashes ...[]byte) error {
	if delay < 0 {
		delay = 0
	}
	sec := int64(delay / time.Second)
	seen := make(map[string]struct{}, len(hashes))
	unique := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		if len(h) != 32 {
			continue
		}
		key := string(h)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, h)
	}
	// Acquire cas_gc_queue PK locks in canonical byte order so concurrent
	// multi-hash transactions never deadlock.
	slices.SortFunc(unique, bytes.Compare)
	for _, h := range unique {
		if _, err := exec.ExecContext(ctx,
			"INSERT INTO cas_gc_queue (sha256, review_after) "+
				"VALUES (?, DATE_ADD(NOW(3), INTERVAL ? SECOND)) "+
				"ON DUPLICATE KEY UPDATE review_after = GREATEST(review_after, VALUES(review_after))",
			h, sec,
		); err != nil {
			return fmt.Errorf("cas: enqueue gc: %w", err)
		}
	}
	return nil
}

// EnqueueReplaced schedules oldHash for GC when it is non-empty and differs
// from newHash.
func EnqueueReplaced(ctx context.Context, exec Execer, delay time.Duration, oldHash, newHash []byte) error {
	if len(oldHash) != 32 || EqualHash(oldHash, newHash) {
		return nil
	}
	return EnqueueGC(ctx, exec, delay, oldHash)
}

// TouchInstantHit checks whether sha256Hex is already registered in cas_blob
// AND physically present in S3 blobs/. On hit, it extends the GC grace window
// under the cas_blob row lock so GC cannot reap the blob while an instant
// upload session is between /uploads/init and /uploads/:session_id/complete.
func TouchInstantHit(ctx context.Context, db *sql.DB, blobs *blob.Client, sha256Hex string, grace time.Duration) (int64, bool, error) {
	norm, ok := blob.NormalizeSHA256Hex(sha256Hex)
	if !ok {
		return 0, false, fmt.Errorf("cas: invalid sha256 %q", sha256Hex)
	}
	rawHash, _ := hex.DecodeString(norm)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var size uint64
	err = tx.QueryRowContext(ctx,
		"SELECT size_bytes FROM cas_blob WHERE sha256 = ? FOR UPDATE", rawHash,
	).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}

	casKey := blob.CASKey(norm)
	s3Size, herr := blobs.Head(ctx, casKey)
	if blob.IsNotFound(herr) {
		// Do not delete cas_blob here: a concurrent Promote commits cas_blob in
		// Step 1 before CopyObject in Step 2, so deleting the row during that
		// window would leave a committed CAS object unindexed in cas_blob. Truly
		// orphaned rows are cleaned up by SweepGCOnce after review_after expires.
		return 0, false, nil
	}
	if herr != nil {
		return 0, false, herr
	}

	if err := EnqueueGC(ctx, tx, grace, rawHash); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	if s3Size > 0 {
		return s3Size, true, nil
	}
	return int64(size), true, nil
}

// Promote atomically promotes tmpKey into blobs/{hex[:2]}/{hex} and deletes
// tmpKey immediately (DESIGN_v2 §3.1.2). When verifyStream is true (mandatory
// for untrusted client uploads), S3's stored object is streamed through SHA-256
// before entering blobs/.
func Promote(ctx context.Context, db *sql.DB, blobs *blob.Client, tmpKey, expectedHex string, expectedSize int64, verifyStream bool) ([]byte, int64, error) {
	return PromoteWithOptions(ctx, db, blobs, tmpKey, expectedHex, expectedSize, verifyStream, true, DefaultPromoteGrace)
}

// PromoteWithOptions is Promote with explicit control over tmpKey deletion and
// the GC grace window (e.g. orchestrator keeps tmpKey until tx.Commit so MQ
// redeliveries stay idempotent, and 12h upload sessions pass a matching grace).
func PromoteWithOptions(ctx context.Context, db *sql.DB, blobs *blob.Client, tmpKey, expectedHex string, expectedSize int64, verifyStream, deleteTmp bool, grace time.Duration) ([]byte, int64, error) {
	normExpected, ok := blob.NormalizeSHA256Hex(expectedHex)
	if !ok {
		return nil, 0, fmt.Errorf("cas: invalid expected sha256 %q", expectedHex)
	}
	if grace <= 0 {
		grace = DefaultPromoteGrace
	}

	rawHash, _ := hex.DecodeString(normExpected)
	casKey := blob.CASKey(normExpected)

	// Idempotent fast-path when blobs/xx/{hex} is already present: objects only
	// enter blobs/ after SHA-256 verification (client uploads) or trusted worker
	// hashing, so a retry after tmpKey deletion can safely reuse casKey.
	if existingSize, herr := blobs.Head(ctx, casKey); herr == nil {
		if expectedSize > 0 && existingSize > 0 && existingSize != expectedSize {
			return nil, 0, fmt.Errorf("cas: existing blob size mismatch on %s: got %d, want %d", casKey, existingSize, expectedSize)
		}
		if verifyStream && tmpKey != "" {
			// Still verify untrusted tmpKey when present so a corrupt upload cannot
			// piggyback on an already-stored blob without proving possession of the bytes;
			// if tmpKey was already promoted & deleted by this session, skip re-read.
			if _, therr := blobs.Head(ctx, tmpKey); therr == nil {
				gotHex, _, verr := blobs.ObjectSHA256(ctx, tmpKey)
				if verr != nil {
					return nil, 0, fmt.Errorf("cas: verify %s: %w", tmpKey, verr)
				}
				if gotHex != normExpected {
					_ = blobs.Delete(ctx, tmpKey)
					return nil, 0, fmt.Errorf("%w: got %s, want %s", ErrDigestMismatch, gotHex, normExpected)
				}
			} else if !blob.IsNotFound(therr) {
				return nil, 0, fmt.Errorf("cas: head %s: %w", tmpKey, therr)
			}
		}
		if err := registerPromotedBlob(ctx, db, rawHash, existingSize, grace); err != nil {
			return nil, 0, err
		}
		if deleteTmp && tmpKey != "" {
			_ = blobs.Delete(ctx, tmpKey)
		}
		return rawHash, existingSize, nil
	} else if !blob.IsNotFound(herr) {
		return nil, 0, fmt.Errorf("cas: head %s: %w", casKey, herr)
	}

	var actualSize int64
	if verifyStream {
		gotHex, n, err := blobs.ObjectSHA256(ctx, tmpKey)
		if err != nil {
			return nil, 0, fmt.Errorf("cas: verify %s: %w", tmpKey, err)
		}
		if gotHex != normExpected {
			_ = blobs.Delete(ctx, tmpKey)
			return nil, 0, fmt.Errorf("%w: got %s, want %s", ErrDigestMismatch, gotHex, normExpected)
		}
		actualSize = n
	} else {
		n, err := blobs.Head(ctx, tmpKey)
		if err != nil {
			return nil, 0, fmt.Errorf("cas: head %s: %w", tmpKey, err)
		}
		if expectedSize > 0 && n != expectedSize {
			return nil, 0, fmt.Errorf("cas: staged size mismatch on %s: got %d, want %d", tmpKey, n, expectedSize)
		}
		actualSize = n
	}

	// Step 1: Pre-register deferred GC review BEFORE copying into blobs/ so a
	// crash mid-CopyObject never leaves an untracked object in blobs/.
	if err := EnqueueGC(ctx, db, grace, rawHash); err != nil {
		return nil, 0, err
	}

	// Step 2: Copy tmpKey -> blobs/xx/{hex}.
	if err := blobs.CopyObject(ctx, tmpKey, casKey); err != nil {
		return nil, 0, fmt.Errorf("cas: copy to %s: %w", casKey, err)
	}

	// Step 3: Upsert cas_blob AFTER blobs/xx/{hex} physically exists so instant
	// upload probes never observe a cas_blob row before CopyObject finishes.
	if err := registerPromotedBlob(ctx, db, rawHash, actualSize, grace); err != nil {
		return nil, 0, err
	}

	if deleteTmp && tmpKey != "" {
		_ = blobs.Delete(ctx, tmpKey)
	}
	return rawHash, actualSize, nil
}

func registerPromotedBlob(ctx context.Context, db *sql.DB, rawHash []byte, actualSize int64, grace time.Duration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		"INSERT INTO cas_blob (sha256, size_bytes) VALUES (?, ?) "+
			"ON DUPLICATE KEY UPDATE size_bytes = VALUES(size_bytes), created_at = NOW(3)",
		rawHash, uint64(max(actualSize, int64(0))),
	); err != nil {
		return fmt.Errorf("cas: register blob: %w", err)
	}
	if err := EnqueueGC(ctx, tx, grace, rawHash); err != nil {
		return err
	}
	return tx.Commit()
}

// RunGC periodically drains due entries from cas_gc_queue.
func RunGC(ctx context.Context, db *sql.DB, blobs *blob.Client, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			deleted, kept, err := SweepGCOnce(ctx, db, blobs, 100)
			if err != nil {
				slog.Error("cas online gc failed", "err", err)
			} else if deleted > 0 || kept > 0 {
				slog.Info("cas online gc swept", "deleted", deleted, "kept", kept)
			}
		}
	}
}

// SweepGCOnce processes up to batchSize due hashes in cas_gc_queue. Each hash
// is reviewed in its own short transaction locking cas_blob FOR UPDATE.
func SweepGCOnce(ctx context.Context, db *sql.DB, blobs *blob.Client, batchSize int) (int, int, error) {
	if batchSize <= 0 {
		batchSize = 100
	}
	rows, err := db.QueryContext(ctx,
		"SELECT sha256 FROM cas_gc_queue WHERE review_after <= NOW(3) ORDER BY review_after ASC LIMIT ?",
		batchSize,
	)
	if err != nil {
		return 0, 0, err
	}
	var candidates [][]byte
	for rows.Next() {
		var h []byte
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		if len(h) == 32 {
			cp := make([]byte, 32)
			copy(cp, h)
			candidates = append(candidates, cp)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	_ = rows.Close()

	var deleted, kept int
	for _, h := range candidates {
		reaped, reviewed, err := reviewOne(ctx, db, blobs, h)
		if err != nil {
			return deleted, kept, err
		}
		if !reviewed {
			continue
		}
		if reaped {
			deleted++
		} else {
			kept++
		}
	}
	return deleted, kept, nil
}

const refExistsQuery = `SELECT
	EXISTS(SELECT 1 FROM video_item WHERE video_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE audio_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE cover_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE cc_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE asr_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE sprite_hash = ?) OR
	EXISTS(SELECT 1 FROM video_item WHERE summary_hash = ?) OR
	EXISTS(SELECT 1 FROM creator WHERE avatar_hash = ?)`

func reviewOne(ctx context.Context, db *sql.DB, blobs *blob.Client, rawHash []byte) (reaped bool, reviewed bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()

	// Lock cas_blob first (the serialization anchor shared with Promote and
	// TouchInstantHit), then verify cas_gc_queue is still due.
	var blobExists int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM cas_blob WHERE sha256 = ? FOR UPDATE", rawHash).Scan(&blobExists)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}

	var due bool
	err = tx.QueryRowContext(ctx,
		"SELECT review_after <= NOW(3) FROM cas_gc_queue WHERE sha256 = ? FOR UPDATE",
		rawHash,
	).Scan(&due)
	if errors.Is(err, sql.ErrNoRows) || !due {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}

	var referenced bool
	if err := tx.QueryRowContext(ctx, refExistsQuery,
		rawHash, rawHash, rawHash, rawHash, rawHash, rawHash, rawHash, rawHash,
	).Scan(&referenced); err != nil {
		return false, false, err
	}

	if referenced {
		if _, err := tx.ExecContext(ctx, "DELETE FROM cas_gc_queue WHERE sha256 = ?", rawHash); err != nil {
			return false, false, err
		}
		if err := tx.Commit(); err != nil {
			return false, false, err
		}
		return false, true, nil
	}

	if blobs != nil {
		casKey := blob.CASKey(EncodeHex(rawHash))
		if derr := blobs.Delete(ctx, casKey); derr != nil && !blob.IsNotFound(derr) {
			return false, false, derr
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cas_blob WHERE sha256 = ?", rawHash); err != nil {
		return false, false, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cas_gc_queue WHERE sha256 = ?", rawHash); err != nil {
		return false, false, err
	}
	if err := tx.Commit(); err != nil {
		return false, false, err
	}
	return true, true, nil
}
