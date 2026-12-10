package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/orchestrator"
	"upseek/internal/providers"
	"upseek/internal/tasks"
)

type taskSnapshot struct {
	ID           uint64  `json:"id"`
	GroupID      uint64  `json:"group_id"`
	Type         string  `json:"type"`
	Status       string  `json:"status"`
	RetryCount   int     `json:"retry_count"`
	ErrorMsg     *string `json:"error_msg"`
	Progress     int     `json:"progress"`
	ProgressText string  `json:"progress_text,omitempty"`
}

type videoSnapshot struct {
	VideoItemID   uint64          `json:"video_item_id"`
	DurationSec   uint32          `json:"duration_sec"`
	HasVideo      bool            `json:"has_video"`
	CoverURL      string          `json:"cover_url"`
	SpriteURL     string          `json:"sprite_url"`
	MediaStatus   string          `json:"media_status"`
	CCStatus      string          `json:"cc_status"`
	ASRStatus     string          `json:"asr_status"`
	SpriteStatus  string          `json:"sprite_status"`
	VisualStatus  string          `json:"visual_status"`
	VisualState   string          `json:"visual_state"`
	VisualModel   string          `json:"visual_model"`
	SummaryStatus string          `json:"summary_status"`
	NormVersion   uint32          `json:"norm_version"`
	Tracks        map[string]bool `json:"tracks"`
	Tasks         []taskSnapshot  `json:"tasks"`
	GroupID       uint64          `json:"group_id"`
	FailedGroupID uint64          `json:"failed_group_id"`
	FailedGroups  []uint64        `json:"failed_groups"`
}

func (s *Server) videoSnapshot(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	snap, err := s.readSnapshot(c, videoID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, snap)
}

func (s *Server) videoEvents(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ch, cancel := s.hub.Subscribe(videoID)
	defer cancel()

	snap, err := s.readSnapshot(c, videoID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()

	writeSSE(c, "snapshot", snap)

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-s.hub.Done():
			return
		case <-ch:
			next, err := s.readSnapshot(c, videoID)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return
				}
				continue
			}
			writeSSE(c, "snapshot", next)
		case <-ticker.C:
			_, _ = fmt.Fprint(c.Writer, ": ping\n\n")
			c.Writer.Flush()
		}
	}
}

const taskEventsMinInterval = 150 * time.Millisecond

// taskEvents streams coalesced task-mutation signals for the Task Center (all
// videos when video_item_id is omitted/0, or scoped to one video_item_id).
func (s *Server) taskEvents(c *gin.Context) {
	var videoID uint64
	if raw := c.Query("video_item_id"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_video_item_id")
			return
		}
		videoID = parsed
	}

	ch, cancel := s.hub.Subscribe(videoID)
	defer cancel()

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()

	writeSSE(c, "ready", gin.H{"ts": time.Now().UnixMilli()})

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()

	var (
		coolTimer *time.Timer
		cooldown  <-chan time.Time
		pending   bool
	)
	defer func() {
		if coolTimer != nil {
			coolTimer.Stop()
		}
	}()

	startCooldown := func() {
		if coolTimer == nil {
			coolTimer = time.NewTimer(taskEventsMinInterval)
		} else {
			coolTimer.Reset(taskEventsMinInterval)
		}
		cooldown = coolTimer.C
	}

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-s.hub.Done():
			return
		case <-ch:
			if cooldown == nil {
				writeSSE(c, "change", gin.H{"ts": time.Now().UnixMilli()})
				pending = false
				startCooldown()
			} else {
				pending = true
			}
		case <-cooldown:
			if pending {
				writeSSE(c, "change", gin.H{"ts": time.Now().UnixMilli()})
				pending = false
				startCooldown()
			} else {
				cooldown = nil
			}
		case <-ping.C:
			_, _ = fmt.Fprint(c.Writer, ": ping\n\n")
			c.Writer.Flush()
		}
	}
}

func writeSSE(c *gin.Context, event string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, string(raw))
	c.Writer.Flush()
}

const currentTasksSQL = "SELECT t.id, t.group_id, t.task_type, t.status, t.retry_count, t.error_msg " +
	"FROM video_task t JOIN (SELECT task_type, MAX(id) AS max_id FROM video_task " +
	"WHERE video_item_id = ? GROUP BY task_type) m ON m.max_id = t.id"

func (s *Server) readSnapshot(c *gin.Context, videoID uint64) (videoSnapshot, error) {
	ctx := c.Request.Context()
	var (
		snap      videoSnapshot
		videoKey  string
		coverKey  string
		spriteKey string
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT id, duration_sec, video_key, cover_key, sprite_key, media_status, cc_status, asr_status, sprite_status, visual_status, visual_model, summary_status, norm_version "+
			"FROM video_item WHERE id = ?",
		videoID).Scan(
		&snap.VideoItemID, &snap.DurationSec, &videoKey, &coverKey, &spriteKey,
		&snap.MediaStatus, &snap.CCStatus, &snap.ASRStatus, &snap.SpriteStatus,
		&snap.VisualStatus, &snap.VisualModel, &snap.SummaryStatus, &snap.NormVersion,
	)
	if err != nil {
		return snap, err
	}
	now := time.Now()
	snap.HasVideo = videoKey != ""
	snap.CoverURL = s.presignGet(coverKey, now)
	snap.SpriteURL = s.presignGet(spriteKey, now)

	active, aerr := providers.LoadVisual(ctx, s.cfg)
	snap.VisualState = computeVisualState(ctx, s.cfg, snap.VisualStatus, snap.VisualModel, active.Space, aerr == nil)

	rows, err := s.db.QueryContext(ctx, currentTasksSQL, videoID)
	if err != nil {
		return snap, err
	}
	defer func() { _ = rows.Close() }()

	snap.Tasks = make([]taskSnapshot, 0, 4)
	failedGroups := map[uint64]bool{}
	for rows.Next() {
		var (
			t      taskSnapshot
			errMsg sql.NullString
		)
		if err := rows.Scan(&t.ID, &t.GroupID, &t.Type, &t.Status, &t.RetryCount, &errMsg); err != nil {
			return snap, err
		}
		if t.GroupID > snap.GroupID {
			snap.GroupID = t.GroupID
		}
		if t.Status == tasks.StatusFailed {
			failedGroups[t.GroupID] = true
			if t.GroupID > snap.FailedGroupID {
				snap.FailedGroupID = t.GroupID
			}
		}
		if errMsg.Valid {
			t.ErrorMsg = &errMsg.String
		}
		snap.Tasks = append(snap.Tasks, t)
	}

	ids := make([]uint64, 0, len(snap.Tasks))
	for _, t := range snap.Tasks {
		ids = append(ids, t.ID)
	}
	liveProgress := s.live.ProgressFor(ctx, ids)
	for i := range snap.Tasks {
		if p, ok := liveProgress[snap.Tasks[i].ID]; ok {
			snap.Tasks[i].Progress = p.Percent
			snap.Tasks[i].ProgressText = p.Text
		}
	}

	if len(failedGroups) > 0 {
		snap.FailedGroups = make([]uint64, 0, len(failedGroups))
		for g := range failedGroups {
			snap.FailedGroups = append(snap.FailedGroups, g)
		}
		sort.Slice(snap.FailedGroups, func(i, j int) bool { return snap.FailedGroups[i] < snap.FailedGroups[j] })
	}

	hasSubtitle := snap.CCStatus == tasks.TrackReady || snap.ASRStatus == tasks.TrackReady
	snap.Tracks = map[string]bool{
		"subtitle": hasSubtitle && snap.NormVersion == uint32(orchestrator.CurrentNormVersion),
		"visual":   snap.VisualStatus == tasks.TrackReady && snap.VisualState != "OUTDATED",
	}
	return snap, rows.Err()
}
