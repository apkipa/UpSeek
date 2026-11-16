// Package tasklive keeps transient task progress and logs in Redis. MySQL stores
// the durable task state machine; progress and stage logs are high-frequency UI
// data that does not justify a schema migration or a row rewrite per event.
package tasklive

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	progressPrefix = "upseek:task:progress:"
	logPrefix      = "upseek:task:log:"
	ttl            = 7 * 24 * time.Hour
	maxLogs        = 200
)

// Progress is the latest reported percentage for one task.
type Progress struct {
	Percent   int       `json:"percent"`
	Text      string    `json:"text"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// Entry is one stage log line. Seq is a millisecond timestamp used only as a
// stable list key; task_id/type identify which member of a group wrote it.
type Entry struct {
	ID        int64     `json:"id"`
	TaskID    uint64    `json:"task_id"`
	Type      string    `json:"type"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

// Store is nil-safe: a nil receiver is a no-op, and a missing Redis client must
// never fail a pipeline stage.
type Store struct{ rdb *redis.Client }

func New(rdb *redis.Client) *Store { return &Store{rdb: rdb} }

func (s *Store) progressKey(taskID uint64) string {
	return fmt.Sprintf("%s%d", progressPrefix, taskID)
}

func (s *Store) logKey(groupID uint64) string {
	return fmt.Sprintf("%s%d", logPrefix, groupID)
}

// Set updates the percentage and stage text. It is intentionally best-effort:
// progress is UI telemetry, not a correctness input.
func (s *Store) Set(ctx context.Context, taskID uint64, percent int, text string) {
	if s == nil || s.rdb == nil || taskID == 0 {
		return
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	text = truncateText(text, 240)
	key := s.progressKey(taskID)
	pipe := s.rdb.Pipeline()
	pipe.HSet(ctx, key, "pct", percent, "text", text, "ts", time.Now().UnixMilli())
	pipe.Expire(ctx, key, ttl)
	_, _ = pipe.Exec(ctx)
}

// Log appends one line to the group's capped log list. Group scope matches the
// task-center panel and avoids one Redis round trip per member.
func (s *Store) Log(ctx context.Context, groupID, taskID uint64, taskType, level, message string) {
	if s == nil || s.rdb == nil || groupID == 0 {
		return
	}
	level = NormalizeLevel(level)
	message = truncateText(message, 900)
	entry := Entry{
		ID:        time.Now().UnixNano(),
		TaskID:    taskID,
		Type:      taskType,
		Level:     level,
		Message:   message,
		CreatedAt: time.Now().UTC(),
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	key := s.logKey(groupID)
	pipe := s.rdb.Pipeline()
	pipe.LPush(ctx, key, raw)
	pipe.LTrim(ctx, key, 0, maxLogs-1)
	pipe.Expire(ctx, key, ttl)
	_, _ = pipe.Exec(ctx)
}

// ProgressFor batch-reads percentages for a task page. Missing keys are simply
// omitted so the API can keep its MySQL row as the source of truth.
func (s *Store) ProgressFor(ctx context.Context, taskIDs []uint64) map[uint64]Progress {
	out := make(map[uint64]Progress, len(taskIDs))
	if s == nil || s.rdb == nil || len(taskIDs) == 0 {
		return out
	}
	pipe := s.rdb.Pipeline()
	cmds := make(map[uint64]*redis.MapStringStringCmd, len(taskIDs))
	for _, id := range taskIDs {
		if id == 0 {
			continue
		}
		cmds[id] = pipe.HGetAll(ctx, s.progressKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return out
	}
	for id, cmd := range cmds {
		values, err := cmd.Result()
		if err != nil || len(values) == 0 {
			continue
		}
		p := Progress{}
		p.Percent, _ = strconv.Atoi(values["pct"])
		p.Text = values["text"]
		if ms, err := strconv.ParseInt(values["ts"], 10, 64); err == nil && ms > 0 {
			p.UpdatedAt = time.UnixMilli(ms).UTC()
		}
		out[id] = p
	}
	return out
}

// Logs returns at most limit entries in chronological order, oldest first.
func (s *Store) Logs(ctx context.Context, groupID uint64, limit int) ([]Entry, error) {
	if s == nil || s.rdb == nil || groupID == 0 {
		return []Entry{}, nil
	}
	if limit < 1 {
		limit = 100
	}
	if limit > maxLogs {
		limit = maxLogs
	}
	raw, err := s.rdb.LRange(ctx, s.logKey(groupID), 0, int64(limit-1)).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(raw))
	// Redis returns newest first because Log uses LPUSH; the UI reads a run
	// chronologically, so reverse the capped page.
	for i := len(raw) - 1; i >= 0; i-- {
		var e Entry
		if err := json.Unmarshal([]byte(raw[i]), &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// DeleteGroup removes transient Redis logs and progress hashes for a deleted task group.
func (s *Store) DeleteGroup(ctx context.Context, groupID uint64, taskIDs ...uint64) {
	if s == nil || s.rdb == nil {
		return
	}
	keys := make([]string, 0, 1+len(taskIDs))
	if groupID > 0 {
		keys = append(keys, s.logKey(groupID))
	}
	for _, id := range taskIDs {
		if id > 0 {
			keys = append(keys, s.progressKey(id))
		}
	}
	if len(keys) > 0 {
		_ = s.rdb.Del(ctx, keys...).Err()
	}
}

// ClearProgress removes stale per-task progress entries (e.g. "失败：...") when
// failed task IDs are reset for a fresh retry run.
func (s *Store) ClearProgress(ctx context.Context, taskIDs ...uint64) {
	if s == nil || s.rdb == nil || len(taskIDs) == 0 {
		return
	}
	keys := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		if id > 0 {
			keys = append(keys, s.progressKey(id))
		}
	}
	if len(keys) > 0 {
		_ = s.rdb.Del(ctx, keys...).Err()
	}
}

// truncateText cuts at a rune boundary so a long Chinese error message cannot
// end in half a character after JSON encoding.
func truncateText(value string, max int) string {
	if len(value) <= max {
		return value
	}
	cut := 0
	for i := range value {
		if i > max {
			break
		}
		cut = i
	}
	return value[:cut]
}

// NormalizeLevel keeps a typo out of the CSS class space.
func NormalizeLevel(level string) string {
	switch strings.ToLower(level) {
	case "warn", "warning":
		return "warn"
	case "error":
		return "error"
	default:
		return "info"
	}
}
