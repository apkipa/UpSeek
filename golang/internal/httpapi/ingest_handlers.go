package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/gin-gonic/gin"

	"upseek/internal/tasks"
)

const uploadPartSize int64 = 8 << 20

type createVideoRequest struct {
	Mode      string `json:"mode"`
	Title     string `json:"title"`
	SourceURL string `json:"source_url"`
}

// createVideo archives a URL_FETCH item via createFromURL. Local file uploads
// use the decoupled /api/v1/uploads/* channel (DESIGN_v2 §3.3, §6.4).
func (s *Server) createVideo(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req createVideoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if req.Mode != "" && req.Mode != "url" {
		fail(c, http.StatusBadRequest, "use_uploads_endpoint")
		return
	}
	s.createFromURL(c, req)
}

func newExternalID(sourceURL string) string {
	if sourceURL != "" {
		sum := sha256.Sum256([]byte(sourceURL))
		return "url_" + hex.EncodeToString(sum[:])[:16]
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return "up_" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

type taskMemberView struct {
	ID           uint64  `json:"id"`
	Type         string  `json:"type"`
	Status       string  `json:"status"`
	RetryCount   int     `json:"retry_count"`
	ErrorMsg     *string `json:"error_msg"`
	Progress     int     `json:"progress"`
	ProgressText string  `json:"progress_text,omitempty"`
}

type taskGroupView struct {
	GroupID     uint64           `json:"group_id"`
	VideoItemID uint64           `json:"video_item_id"`
	EntryType   string           `json:"entry_type"`
	Status      string           `json:"status"`
	Title       string           `json:"title"`
	CreatorName string           `json:"creator_name"`
	UpdatedAt   string           `json:"updated_at"`
	Members     []taskMemberView `json:"members"`

	latest time.Time
}

func (s *Server) listTasks(c *gin.Context) {
	ctx := c.Request.Context()
	var videoID uint64
	if raw := c.Query("video_item_id"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_video_item_id")
			return
		}
		videoID = parsed
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}

	where := " WHERE (? = 0 OR t.video_item_id = ?)"
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(DISTINCT t.group_id) FROM video_task t"+where, videoID, videoID).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if total == 0 {
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": 0, "page": page, "size": size})
		return
	}
	maxPage := (total + size - 1) / size
	if page > maxPage {
		page = maxPage
	}
	offset := (page - 1) * size

	idRows, err := s.db.QueryContext(ctx,
		"SELECT t.group_id FROM video_task t"+where+
			" GROUP BY t.group_id ORDER BY t.group_id DESC LIMIT ? OFFSET ?",
		videoID, videoID, size, offset)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	groupIDs := make([]uint64, 0, size)
	for idRows.Next() {
		var gid uint64
		if err := idRows.Scan(&gid); err != nil {
			_ = idRows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		groupIDs = append(groupIDs, gid)
	}
	_ = idRows.Close()
	if err := idRows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(groupIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": total, "page": page, "size": size})
		return
	}

	marks := make([]string, 0, len(groupIDs))
	args := make([]any, 0, len(groupIDs))
	for _, gid := range groupIDs {
		marks = append(marks, "?")
		args = append(args, gid)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT t.id, t.video_item_id, t.task_type, t.group_id, t.status, t.retry_count, t.error_msg, "+
			"COALESCE(v.title, ''), COALESCE(c.name, ''), t.updated_at "+
			"FROM video_task t LEFT JOIN video_item v ON v.id = t.video_item_id "+
			"LEFT JOIN creator c ON c.id = v.creator_id "+
			"WHERE t.group_id IN ("+strings.Join(marks, ",")+") ORDER BY t.group_id DESC, t.id ASC",
		args...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	order := make([]uint64, 0, len(groupIDs))
	groups := make(map[uint64]*taskGroupView, len(groupIDs))
	for rows.Next() {
		var (
			m       taskMemberView
			gid     uint64
			itemID  uint64
			errMsg  sql.NullString
			title   string
			creator string
			updated time.Time
		)
		if err := rows.Scan(&m.ID, &itemID, &m.Type, &gid, &m.Status, &m.RetryCount, &errMsg, &title, &creator, &updated); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if errMsg.Valid {
			m.ErrorMsg = &errMsg.String
		}
		g, ok := groups[gid]
		if !ok {
			g = &taskGroupView{GroupID: gid, VideoItemID: itemID, Title: title, CreatorName: creator, latest: updated}
			g.UpdatedAt = updated.Format(time.RFC3339)
			groups[gid] = g
			order = append(order, gid)
		} else if updated.After(g.latest) {
			g.latest = updated
			g.UpdatedAt = updated.Format(time.RFC3339)
		}
		g.Members = append(g.Members, m)
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	taskIDs := make([]uint64, 0, len(groups)*4)
	for _, g := range groups {
		for _, m := range g.Members {
			taskIDs = append(taskIDs, m.ID)
		}
	}
	liveProgress := s.live.ProgressFor(ctx, taskIDs)
	for _, g := range groups {
		for i := range g.Members {
			if p, ok := liveProgress[g.Members[i].ID]; ok {
				g.Members[i].Progress = p.Percent
				g.Members[i].ProgressText = p.Text
			}
		}
	}

	current := make(map[string]uint64)
	videoSet := make(map[uint64]bool)
	for _, g := range groups {
		videoSet[g.VideoItemID] = true
	}
	if len(videoSet) > 0 {
		args := make([]any, 0, len(videoSet))
		marks := make([]string, 0, len(videoSet))
		for id := range videoSet {
			args = append(args, id)
			marks = append(marks, "?")
		}
		q := "SELECT video_item_id, task_type, MAX(id) FROM video_task WHERE video_item_id IN (" +
			strings.Join(marks, ",") + ") GROUP BY video_item_id, task_type"
		if slotRows, serr := s.db.QueryContext(ctx, q, args...); serr == nil {
			for slotRows.Next() {
				var (
					vid uint64
					typ string
					mid uint64
				)
				if slotRows.Scan(&vid, &typ, &mid) == nil {
					current[fmt.Sprintf("%d:%s", vid, typ)] = mid
				}
			}
			if rerr := slotRows.Err(); rerr != nil {
				slog.Warn("task slot scan", "err", rerr)
			}
			_ = slotRows.Close()
		}
	}

	items := make([]taskGroupView, 0, len(order))
	for _, gid := range order {
		g := groups[gid]
		if len(g.Members) > 0 {
			g.EntryType = g.Members[0].Type
		}
		g.Status = aggregateStatus(g, current)
		items = append(items, *g)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

func aggregateStatus(g *taskGroupView, current map[string]uint64) string {
	var (
		active int
		failed int
		done   int
		cancel int
	)
	for _, m := range g.Members {
		switch m.Status {
		case tasks.StatusFailed:
			failed++
		case tasks.StatusCancelled:
			cancel++
		case tasks.StatusDone:
			done++
		default:
			active++
		}
	}
	switch {
	case active > 0:
		return "processing"
	case cancel > 0:
		return "cancelled"
	case failed > 0:
		for _, m := range g.Members {
			if m.Status == tasks.StatusFailed && current[fmt.Sprintf("%d:%s", g.VideoItemID, m.Type)] != m.ID {
				return "failed"
			}
		}
		return "failed_retryable"
	case done > 0:
		return "done"
	default:
		return "cancelled"
	}
}

func (s *Server) videoIDParam(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return 0, false
	}
	return id, true
}

func (s *Server) lockVideoOrFail(c *gin.Context, tx *sql.Tx, videoID uint64) bool {
	if err := tasks.LockVideo(c.Request.Context(), tx, videoID); err != nil {
		if errors.Is(err, tasks.ErrVideoNotFound) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return false
	}
	return true
}

func totalParts(total, partSize int64) int {
	if partSize <= 0 {
		return 0
	}
	n := int(total / partSize)
	if total%partSize != 0 {
		n++
	}
	return n
}

func missingParts(total, partSize int64, have []types.Part) []int {
	existing := make(map[int32]struct{}, len(have))
	for _, p := range have {
		if p.PartNumber != nil {
			existing[*p.PartNumber] = struct{}{}
		}
	}
	missing := make([]int, 0, totalParts(total, partSize))
	for i := 1; i <= totalParts(total, partSize); i++ {
		if _, ok := existing[int32(i)]; !ok {
			missing = append(missing, i)
		}
	}
	sort.Ints(missing)
	return missing
}
