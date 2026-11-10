package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/queue"
	"upseek/internal/tasks"
)

// Result carries the only field that cannot be derived from object keys:
// FRAMES reports the probed duration (DESIGN_v2 §6.3).
type Result struct {
	DurationSec *float64
}

// taskPayload reads the task's claim-time payload; workers add facts that the
// DoneMessage deliberately does not carry (§6.3: result is duration only).
func taskPayload(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID uint64) map[string]any {
	var raw []byte
	if err := q.QueryRowContext(ctx, "SELECT payload_json FROM video_task WHERE id = ?", taskID).Scan(&raw); err != nil {
		return map[string]any{}
	}
	m := map[string]any{}
	_ = json.Unmarshal(raw, &m)
	return m
}

// Service applies TASK_DONE events. All state changes happen under the
// video_item row lock so dispatch decisions stay serialized.
type Service struct {
	db    *sql.DB
	blob  *blob.Client
	pub   queue.Publisher
	cache *redis.Client
}

func New(db *sql.DB, bl *blob.Client) *Service {
	return &Service{db: db, blob: bl, pub: queue.NoopPublisher{}}
}

// WithPublisher enables out-of-band dispatch: promoted rows are announced on
// the queue instead of being discovered by an in-process poller.
func (s *Service) WithPublisher(p queue.Publisher) *Service {
	s.pub = p
	return s
}

// WithDocCache lets INDEX settlement drop the cached SubtitleDoc copies (§3.1 ④).
func (s *Service) WithDocCache(c *redis.Client) *Service {
	s.cache = c
	return s
}

// Close finalizes a task. It is idempotent: a row that is no longer RUNNING is
// ignored, which makes duplicate TASK_DONE deliveries harmless.
func (s *Service) Close(ctx context.Context, taskID uint64, taskErr error, res Result) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The video_item lock serializes every dispatch decision; take it before
	// locking the task row so close cannot deadlock against retry/cancel/upload
	// paths that already hold the video lock and then lock group rows.
	row, err := tasks.GetByID(ctx, tx, taskID, false)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if row == nil {
		return nil
	}
	if err := tasks.LockVideo(ctx, tx, row.VideoItemID); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	row, err = tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if row == nil || row.Status != tasks.StatusRunning {
		return nil
	}

	if taskErr != nil {
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
			tasks.StatusFailed, trimErr(taskErr), row.ID); err != nil {
			return fmt.Errorf("Close: %w", err)
		}
		if err := s.failDescendants(ctx, tx, row); err != nil {
			return fmt.Errorf("Close: %w", err)
		}
		return tx.Commit()
	}

	if err := s.applyFacts(ctx, tx, row, res); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = NULL WHERE id = ?", tasks.StatusDone, row.ID); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	promoted, err := s.promote(ctx, tx, row)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("Close: %w", err)
	}

	// A settled INDEX points at freshly rebuilt docs; drop both cached tracks so
	// the next read cannot reuse the previous norm generation (§3.1 ④).
	if row.Type == tasks.TypeIndex && s.cache != nil {
		for _, track := range []string{"cc", "asr"} {
			_ = s.cache.Del(ctx, fmt.Sprintf("upseek:subdoc:%d:%s", row.VideoItemID, track)).Err()
		}
	}
	s.cleanupContent(ctx, row.VideoItemID, row.Type, row.ID)
	for _, id := range promoted {
		s.publishTask(ctx, id)
	}
	return nil
}

// FailTask terminalizes a row that a dead-letter queue gave up on. It is a
// no-op when the row already reached a terminal state (duplicate delivery).
func (s *Service) FailTask(ctx context.Context, taskID uint64, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	row, err := tasks.GetByID(ctx, tx, taskID, false)
	if err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	if row == nil || tasks.IsTerminal(row.Status) {
		return nil
	}
	if err := tasks.LockVideo(ctx, tx, row.VideoItemID); err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	row, err = tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	if row == nil || tasks.IsTerminal(row.Status) {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
		tasks.StatusFailed, trimErr(errors.New(reason)), row.ID); err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	if err := s.failDescendants(ctx, tx, row); err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	return tx.Commit()
}

// FailPendingTask records a dispatch failure only while the row is still
// PENDING, and propagates the failure to descendants under the video lock. A
// message that already reached a consumer must not be killed (§3.1.4).
func (s *Service) FailPendingTask(ctx context.Context, taskID uint64, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row, err := tasks.GetByID(ctx, tx, taskID, false)
	if err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	if row == nil || row.Status != tasks.StatusPending {
		return nil
	}
	if err := tasks.LockVideo(ctx, tx, row.VideoItemID); err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	row, err = tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	if row == nil || row.Status != tasks.StatusPending {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
		tasks.StatusFailed, trimErr(errors.New(reason)), row.ID); err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	if err := s.failDescendants(ctx, tx, row); err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	return tx.Commit()
}

// headFact reports whether an immutable object exists. Only a definite 404 is
// "absent"; transport/ambiguous errors are returned so the close is retried.
func (s *Service) headFact(ctx context.Context, key string) (bool, error) {
	if _, err := s.blob.Head(ctx, s.blob.Perm, key); err == nil {
		return true, nil
	} else if blob.IsNotFound(err) {
		return false, nil
	} else {
		return false, err
	}
}

// cleanupContent best-effort removes obsolete immutable objects after a flip
// (DESIGN_v2 §3.1④). Only generations older than the stamped one are removed:
// a concurrent redo may already have written a newer object while its task is
// still RUNNING, and deleting that object would turn a successful worker into
// a TASK_DONE whose artefact vanished. When the stamped version is 0 (an empty
// ASR track, a missing CC track), only the closing node's own older objects are
// removed, never a sibling's in-flight generation.
func (s *Service) cleanupContent(ctx context.Context, videoID uint64, closingType string, closingID uint64) {
	var cc, asr, summary sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		"SELECT cc_ver, asr_ver, summary_ver FROM video_item WHERE id = ?", videoID).
		Scan(&cc, &asr, &summary); err != nil {
		return
	}
	closingKind := contentKindForTask(closingType)
	for kind, ver := range map[string]sql.NullInt64{"cc": cc, "asr": asr, "summary": summary} {
		prefix := fmt.Sprintf("content/%d/%s.", videoID, kind)
		keys, err := s.blob.ListKeys(ctx, s.blob.Perm, prefix)
		if err != nil {
			continue
		}
		for _, key := range keys {
			keyVer, ok := contentKeyVersion(key, prefix)
			if !ok {
				continue
			}
			switch {
			case ver.Valid && ver.Int64 > 0:
				if keyVer >= uint64(ver.Int64) {
					continue
				}
			case kind == closingKind:
				if keyVer >= closingID {
					continue
				}
			default:
				continue
			}
			_ = s.blob.Delete(ctx, s.blob.Perm, key)
		}
	}
}

func contentKindForTask(taskType string) string {
	switch taskType {
	case tasks.TypeMedia:
		return "cc"
	case tasks.TypeASR:
		return "asr"
	case tasks.TypeSummary:
		return "summary"
	}
	return ""
}

func contentKeyVersion(key, prefix string) (uint64, bool) {
	if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, ".json") {
		return 0, false
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(key, prefix), ".json")
	ver, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, false
	}
	return ver, true
}

// publishTask announces a newly promoted child; a publish failure flips the
// still-PENDING row to FAILED instead of leaving it invisible (§3.1③).
func (s *Service) publishTask(ctx context.Context, taskID uint64) {
	row, err := tasks.GetByID(ctx, s.db, taskID, false)
	if err != nil || row == nil {
		return
	}
	var (
		creatorID  uint64
		externalID string
		partID     string
	)
	if err := s.db.QueryRowContext(ctx,
		"SELECT creator_id, external_id, part_id FROM video_item WHERE id = ?", row.VideoItemID).
		Scan(&creatorID, &externalID, &partID); err != nil {
		return
	}
	msg := queue.WorkMessage{
		TraceID:     queue.NewTraceID(),
		VideoItemID: row.VideoItemID,
		TaskType:    row.Type,
		TaskID:      row.ID,
		CreatorID:   creatorID,
		ExternalID:  externalID,
		PartID:      partID,
		Stage:       queue.TagForType(row.Type),
		Attempt:     row.RetryCount,
	}
	if err := s.pub.PublishWork(ctx, msg); err != nil {
		slog.Error("orchestrator publish", "task_id", taskID, "err", err)
		if ferr := s.FailPendingTask(ctx, taskID, "publish_failed: "+err.Error()); ferr != nil {
			slog.Error("orchestrator mark failed", "task_id", taskID, "err", ferr)
		}
	}
}

func (s *Service) applyFacts(ctx context.Context, tx *sql.Tx, row *tasks.Row, res Result) error {
	payload := taskPayload(ctx, tx, row.ID)
	switch row.Type {
	case tasks.TypeMedia:
		mediaKey := fmt.Sprintf("media/%d/video.m4s", row.VideoItemID)
		exists, err := s.headFact(ctx, mediaKey)
		if err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
		mediaVer := uint64(0)
		if exists {
			mediaVer = row.ID
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET media_ver = ? WHERE id = ?", mediaVer, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
		// The platform cover/avatar are archived with the media package; MEDIA
		// settles them before FRAMES, whose fallback only fills an empty cover_key
		// (§3.1 ④). ASR/SUMMARY repeat the same idempotent backfill below because
		// the design names all three settling nodes.
		if err := s.backfillCoverAvatar(ctx, tx, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
		if space, _ := payload["owner_space"].(string); space != "" {
			if _, err := tx.ExecContext(ctx,
				"UPDATE creator c JOIN video_item v ON v.creator_id = c.id SET c.space_url = ? WHERE v.id = ? AND c.space_url = ''",
				space, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts: %w", err)
			}
		}
		ccState, _ := payload["cc_state"].(string)
		switch ccState {
		case "found":
			ccKey := fmt.Sprintf("content/%d/cc.%d.json", row.VideoItemID, row.ID)
			ccExists, cerr := s.headFact(ctx, ccKey)
			if cerr != nil {
				return cerr
			}
			if !ccExists {
				// A "found" verdict without its object is an internal inconsistency,
				// not a platform that definitely has no CC. Fail the close so the
				// task is redelivered instead of flattening the track to 0 (§3.3).
				return fmt.Errorf("cc object %s missing for found verdict", ccKey)
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cc_ver = ? WHERE id = ?", row.ID, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts: %w", err)
			}
		case "absent":
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cc_ver = 0 WHERE id = ?", row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts: %w", err)
			}
		case "unknown":
			// No credentials / no interface / suspected stale: only a first-time
			// verdict may leave the track NULL. A redo must not clear an already
			// READY cc_ver (DESIGN_v2 §3.3): unknown means "this attempt could not
			// observe CC", not "the platform definitely has none".
		}
	case tasks.TypeFrames:
		if res.DurationSec != nil {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET duration_sec = ? WHERE id = ?", uint32(*res.DurationSec), row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts: %w", err)
			}
		}
		coverKey := fmt.Sprintf("covers/%d.webp", row.VideoItemID)
		if ok, err := s.headFact(ctx, coverKey); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		} else if ok {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cover_key = ? WHERE id = ? AND cover_key = ''", coverKey, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts: %w", err)
			}
		}
	case tasks.TypeASR, tasks.TypeSummary:
		// The object key derives from the task id; only a definite 404 means "no
		// asset". An ambiguous S3 error aborts the close so the message is
		// redelivered instead of flattening the fact to 0 (DESIGN_v2 §3.1④).
		key := fmt.Sprintf("content/%d/%s.%d.json", row.VideoItemID, objectNoun(row.Type), row.ID)
		exists, err := s.headFact(ctx, key)
		if err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
		ver := uint64(0)
		if exists {
			ver = row.ID
		}
		column := "asr_ver"
		if row.Type == tasks.TypeSummary {
			column = "summary_ver"
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET "+column+" = ? WHERE id = ?", ver, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
		if err := s.backfillCoverAvatar(ctx, tx, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
	case tasks.TypeVisual:
		// The generation is stamped from the claim-time payload space (§3.1 ④).
		space, _ := payload["space"].(string)
		points, _ := payload["points"].(float64)
		ver := uint64(0)
		if points > 0 {
			ver = row.ID
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET visual_ver = ?, visual_model = ? WHERE id = ?",
			ver, space, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
	case tasks.TypeIndex:
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET norm_version = ? WHERE id = ?", CurrentNormVersion, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts: %w", err)
		}
	}
	return nil
}

// backfillCoverAvatar fills empty cover/avatar pointers from objects already in
// the permanent bucket. It is idempotent and only fills blanks, so every
// settling node can call it without overriding a newer fact (§3.1 ④).
func (s *Service) backfillCoverAvatar(ctx context.Context, tx *sql.Tx, videoID uint64) error {
	coverKey := fmt.Sprintf("covers/%d.webp", videoID)
	if ok, err := s.headFact(ctx, coverKey); err != nil {
		return fmt.Errorf("backfillCoverAvatar: %w", err)
	} else if ok {
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET cover_key = ? WHERE id = ? AND cover_key = ''", coverKey, videoID); err != nil {
			return fmt.Errorf("backfillCoverAvatar: %w", err)
		}
	}
	var creatorID uint64
	if err := tx.QueryRowContext(ctx,
		"SELECT creator_id FROM video_item WHERE id = ?", videoID).Scan(&creatorID); err != nil {
		return fmt.Errorf("backfillCoverAvatar: %w", err)
	}
	avatarKey := fmt.Sprintf("avatars/%d.webp", creatorID)
	if ok, err := s.headFact(ctx, avatarKey); err != nil {
		return fmt.Errorf("backfillCoverAvatar: %w", err)
	} else if ok {
		if _, err := tx.ExecContext(ctx,
			"UPDATE creator SET avatar_key = ? WHERE id = ? AND avatar_key = ''", avatarKey, creatorID); err != nil {
			return fmt.Errorf("backfillCoverAvatar: %w", err)
		}
	}
	return nil
}

func objectNoun(taskType string) string {
	switch taskType {
	case tasks.TypeASR:
		return "asr"
	case tasks.TypeSummary:
		return "summary"
	case tasks.TypeMedia:
		return "media"
	}
	return "unknown"
}

// promote moves WAITING children of this group to PENDING once every input is
// settled. A FAILED/CANCELLED input fails the child instead of leaving it
// waiting forever.
func (s *Service) promote(ctx context.Context, tx *sql.Tx, parent *tasks.Row) ([]uint64, error) {
	promoted := make([]uint64, 0, 2)
	for _, child := range tasks.ChildrenOf(parent.Type) {
		var (
			childID     uint64
			childStatus string
		)
		err := tx.QueryRowContext(ctx,
			"SELECT id, status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
			parent.GroupID, child).Scan(&childID, &childStatus)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return promoted, err
		}
		if childStatus != tasks.StatusWaiting {
			continue
		}

		ready := true
		busted := false
		for _, in := range tasks.InputsOf(child) {
			st, err := memberStatus(ctx, tx, parent.GroupID, in)
			if err != nil {
				return promoted, err
			}
			switch st {
			case "":
				// No member in this group: the input is absent, which counts as
				// settled (DESIGN_v2 §3.1④ "缺席 ≠ 失败").
			case tasks.StatusDone:
			case tasks.StatusFailed, tasks.StatusCancelled:
				busted = true
			default:
				ready = false
			}
		}
		if busted {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
				tasks.StatusFailed, "upstream_failed", childID); err != nil {
				return promoted, err
			}
			continue
		}
		if ready {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_task SET status = ? WHERE id = ?", tasks.StatusPending, childID); err != nil {
				return promoted, err
			}
			promoted = append(promoted, childID)
		}
	}
	return promoted, nil
}

func (s *Service) failDescendants(ctx context.Context, tx *sql.Tx, parent *tasks.Row) error {
	for _, child := range tasks.ChildrenOf(parent.Type) {
		var childID uint64
		var childStatus string
		err := tx.QueryRowContext(ctx,
			"SELECT id, status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
			parent.GroupID, child).Scan(&childID, &childStatus)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
		if tasks.IsTerminal(childStatus) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
			tasks.StatusFailed, "upstream_failed", childID); err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
		if err := s.failDescendants(ctx, tx, &tasks.Row{Type: child, GroupID: parent.GroupID}); err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
	}
	return nil
}

func memberStatus(ctx context.Context, tx *sql.Tx, groupID uint64, taskType string) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx,
		"SELECT status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
		groupID, taskType).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

// CurrentNormVersion is the subtitle normalization rule version; bumping it
// forces a rebuild of every Bleve document.
const CurrentNormVersion = 1

func trimErr(err error) string {
	msg := err.Error()
	if len(msg) > 1000 {
		return msg[:1000]
	}
	return msg
}
