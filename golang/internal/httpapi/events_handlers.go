package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/orchestrator"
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
	VideoItemID uint64          `json:"video_item_id"`
	MediaVer    *uint64         `json:"media_ver"`
	CCVer       *uint64         `json:"cc_ver"`
	ASRVer      *uint64         `json:"asr_ver"`
	VisualVer   *uint64         `json:"visual_ver"`
	SummaryVer  *uint64         `json:"summary_ver"`
	NormVersion uint32          `json:"norm_version"`
	Tracks      map[string]bool `json:"tracks"`
	Tasks       []taskSnapshot  `json:"tasks"`
	GroupID     uint64          `json:"group_id"`
	// FailedGroupID is the newest group that still has a FAILED member. Retrying
	// the newest group overall can miss the failure when a later manual SUMMARY
	// run sits in a different group (§3.1⑥).
	FailedGroupID uint64 `json:"failed_group_id"`
	// FailedGroups lists every group with a FAILED member, so the UI can retry
	// all of them instead of only the newest one (§3.1⑥).
	FailedGroups []uint64 `json:"failed_groups"`
}

// videoSnapshot serves the same aggregate state as the SSE snapshot. Clients
// that cannot keep an EventSource open use it as a bounded REST fallback
// instead of walking every page of the task history.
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

// videoEvents streams the aggregate state of one video. The initial snapshot is
// sent immediately, then one refresh per state change, plus a heartbeat so
// proxies keep the connection open.
func (s *Server) videoEvents(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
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

	snap, err := s.readSnapshot(c, videoID)
	if err != nil {
		writeSSE(c, "error", gin.H{"error": err.Error()})
		return
	}
	writeSSE(c, "snapshot", snap)

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ch:
			next, err := s.readSnapshot(c, videoID)
			if err != nil {
				continue
			}
			writeSSE(c, "snapshot", next)
		case <-ticker.C:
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
	var (
		snap     videoSnapshot
		mediaVer sql.NullInt64
		ccVer    sql.NullInt64
		asrVer   sql.NullInt64
		visVer   sql.NullInt64
		sumVer   sql.NullInt64
	)
	err := s.db.QueryRowContext(c.Request.Context(),
		"SELECT id, media_ver, cc_ver, asr_ver, visual_ver, summary_ver, norm_version FROM video_item WHERE id = ?",
		videoID).Scan(&snap.VideoItemID, &mediaVer, &ccVer, &asrVer, &visVer, &sumVer, &snap.NormVersion)
	if err != nil {
		return snap, err
	}
	snap.MediaVer = nullU64(mediaVer)
	snap.CCVer = nullU64(ccVer)
	snap.ASRVer = nullU64(asrVer)
	snap.VisualVer = nullU64(visVer)
	snap.SummaryVer = nullU64(sumVer)

	rows, err := s.db.QueryContext(c.Request.Context(), currentTasksSQL, videoID)
	if err != nil {
		return snap, err
	}
	defer func() { _ = rows.Close() }()

	snap.Tasks = make([]taskSnapshot, 0, 6)
	failedGroups := map[uint64]bool{}
	indexDone := false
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
		if t.Status == "FAILED" {
			failedGroups[t.GroupID] = true
			if t.GroupID > snap.FailedGroupID {
				snap.FailedGroupID = t.GroupID
			}
		}
		if errMsg.Valid {
			t.ErrorMsg = &errMsg.String
		}
		if t.Type == "INDEX" && t.Status == "DONE" {
			indexDone = true
		}
		snap.Tasks = append(snap.Tasks, t)
	}

	ids := make([]uint64, 0, len(snap.Tasks))
	for _, t := range snap.Tasks {
		ids = append(ids, t.ID)
	}
	liveProgress := s.live.ProgressFor(c.Request.Context(), ids)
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

	// The subtitle track opens only once INDEX settled and both source verdicts
	// are final (§1.2 SSE). A NULL cc_ver/asr_ver is undecided, not absent: an
	// absent track settles to 0, while an unreadable CC leaves NULL.
	snap.Tracks = map[string]bool{
		"subtitle": indexDone && snap.CCVer != nil && snap.ASRVer != nil &&
			snap.NormVersion == uint32(orchestrator.CurrentNormVersion),
		"visual": snap.VisualVer != nil && *snap.VisualVer > 0,
	}
	return snap, rows.Err()
}
