package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	TypeMedia   = "MEDIA"
	TypeFrames  = "FRAMES"
	TypeASR     = "ASR"
	TypeIndex   = "INDEX"
	TypeVisual  = "VISUAL"
	TypeSummary = "SUMMARY"

	StatusWaiting   = "WAITING"
	StatusPending   = "PENDING"
	StatusRunning   = "RUNNING"
	StatusFailed    = "FAILED"
	StatusDone      = "DONE"
	StatusCancelled = "CANCELLED"
)

// DAG edges shared by the orchestrator and the task-ops endpoints.
var dagChildren = map[string][]string{
	TypeMedia:  {TypeFrames, TypeASR},
	TypeFrames: {TypeVisual},
	TypeASR:    {TypeIndex},
	TypeVisual: {TypeSummary},
	TypeIndex:  {TypeSummary},
}

var dagInputs = map[string][]string{
	TypeFrames:  {TypeMedia},
	TypeASR:     {TypeMedia},
	TypeVisual:  {TypeFrames},
	TypeIndex:   {TypeASR},
	TypeSummary: {TypeVisual, TypeIndex},
}

func ChildrenOf(t string) []string { return dagChildren[t] }
func InputsOf(t string) []string   { return dagInputs[t] }

func IsTerminal(status string) bool {
	switch status {
	case StatusDone, StatusFailed, StatusCancelled:
		return true
	}
	return false
}

// Row mirrors video_task. Payload is the raw JSON object.
type Row struct {
	ID          uint64
	VideoItemID uint64
	Type        string
	GroupID     uint64
	Status      string
	RetryCount  int
	ErrorMsg    *string
	Payload     []byte
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const rowColumns = "id, video_item_id, task_type, group_id, status, retry_count, error_msg, payload_json, created_at, updated_at"

func scanRow(sc interface{ Scan(...any) error }) (Row, error) {
	var (
		r       Row
		errMsg  sql.NullString
		payload []byte
	)
	if err := sc.Scan(&r.ID, &r.VideoItemID, &r.Type, &r.GroupID, &r.Status, &r.RetryCount, &errMsg, &payload, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return Row{}, err
	}
	if errMsg.Valid {
		r.ErrorMsg = &errMsg.String
	}
	r.Payload = payload
	return r, nil
}

// Queryer is satisfied by *sql.DB and *sql.Tx.
type Queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// CurrentRow returns the slot head (max id) for one (video, type), locking it
// when run inside a transaction.
func CurrentRow(ctx context.Context, q Queryer, videoID uint64, taskType string, forUpdate bool) (*Row, error) {
	query := "SELECT " + rowColumns + " FROM video_task WHERE video_item_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1"
	if forUpdate {
		query += " FOR UPDATE"
	}
	r, err := scanRow(q.QueryRowContext(ctx, query, videoID, taskType))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// GetByID loads one row by id, optionally locking it.
func GetByID(ctx context.Context, q Queryer, id uint64, forUpdate bool) (*Row, error) {
	query := "SELECT " + rowColumns + " FROM video_task WHERE id = ?"
	if forUpdate {
		query += " FOR UPDATE"
	}
	r, err := scanRow(q.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SlotConflict reports the first task type whose slot head is still running.
func SlotConflict(ctx context.Context, q Queryer, videoID uint64, types []string) (string, error) {
	for _, t := range types {
		row, err := CurrentRow(ctx, q, videoID, t, true)
		if err != nil {
			return "", err
		}
		if row != nil && !IsTerminal(row.Status) {
			return t, nil
		}
	}
	return "", nil
}

// Execer is satisfied by *sql.DB and *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// IsUploadMedia reports whether a task row is a client-driven upload MEDIA slot
// that workers and startup reconciliation must skip (§3.1.4①).
func IsUploadMedia(taskType string, payload []byte) bool {
	if taskType != TypeMedia || len(payload) == 0 {
		return false
	}
	var p struct {
		Driver string `json:"driver"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Driver == "upload"
}

// FailIfPending records a dispatch failure only while the row is still PENDING:
// a message that already reached a consumer must not be killed (§3.1.4).
func FailIfPending(ctx context.Context, q Execer, taskID uint64, reason string) error {
	_, err := q.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ? AND status = ?",
		StatusFailed, reason, taskID, StatusPending)
	if err != nil {
		return fmt.Errorf("FailIfPending: %w", err)
	}
	return nil
}

// Node is one member of a dispatch group. Status overrides the anchor-first
// default when the caller already knows which inputs have verdicts (redo).
type Node struct {
	Type    string
	Payload any
	Status  string
}

// CreateGroup inserts one dispatch group inside tx. The first row is the group
// anchor: its id becomes group_id for every member. MEDIA is driven by a worker
// or the upload API and therefore starts PENDING; downstream nodes wait.
func CreateGroup(ctx context.Context, tx *sql.Tx, videoID uint64, nodes []Node) (uint64, map[string]uint64, error) {
	ids := make(map[string]uint64, len(nodes))
	var order []uint64

	for i, n := range nodes {
		status := n.Status
		if status == "" {
			status = StatusWaiting
			if i == 0 {
				status = StatusPending
			}
		}
		var payload any
		if n.Payload != nil {
			raw, err := json.Marshal(n.Payload)
			if err != nil {
				return 0, nil, err
			}
			payload = string(raw)
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO video_task (video_item_id, task_type, group_id, status, payload_json) VALUES (?, ?, 0, ?, ?)",
			videoID, n.Type, status, payload)
		if err != nil {
			return 0, nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, nil, err
		}
		ids[n.Type] = uint64(id)
		order = append(order, uint64(id))
	}

	groupID := order[0]
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(order)), ",")
	args := make([]any, 0, len(order)+1)
	args = append(args, groupID)
	for _, id := range order {
		args = append(args, id)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE video_task SET group_id = ? WHERE id IN ("+placeholders+")", args...); err != nil {
		return 0, nil, err
	}
	return groupID, ids, nil
}

// ErrVideoNotFound distinguishes a missing video from a database failure at
// call sites that map the error to HTTP status.
var ErrVideoNotFound = errors.New("video_item not found")

// LockVideo takes the video_item row lock that serializes dispatch decisions.
func LockVideo(ctx context.Context, tx *sql.Tx, videoID uint64) error {
	var id uint64
	err := tx.QueryRowContext(ctx, "SELECT id FROM video_item WHERE id = ? FOR UPDATE", videoID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %d", ErrVideoNotFound, videoID)
	}
	if err != nil {
		return fmt.Errorf("LockVideo: %w", err)
	}
	return nil
}
