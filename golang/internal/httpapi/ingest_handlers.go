package httpapi

import (
	"database/sql"
	"errors"
	"fmt"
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

type createVideoURLItem struct {
	Title     string `json:"title"`
	SourceURL string `json:"source_url"`
}

type createVideoRequest struct {
	Mode      string               `json:"mode"`
	Title     string               `json:"title"`
	SourceURL string               `json:"source_url"`
	Items     []createVideoURLItem `json:"items"`
}

// createVideo archives one or up to previewLimit URL_FETCH items via
// createFromURL / createBatchFromURL. Local file uploads use the decoupled
// /api/v1/uploads/* channel (DESIGN_v2 §3.3, §6.4).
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
	if len(req.Items) > 0 {
		if len(req.Items) > previewLimit {
			fail(c, http.StatusBadRequest, "too_many_items")
			return
		}
		s.createBatchFromURL(c, req.Items)
		return
	}
	s.createFromURL(c, req)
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

	latest   time.Time
	hasVideo bool
}

type taskSummaryCounts struct {
	Processing int `json:"processing"`
	Retryable  int `json:"retryable"`
	Done       int `json:"done"`
	Terminal   int `json:"terminal"`
}

func (s *Server) queryTaskSummary(ctx *gin.Context, videoID uint64) (taskSummaryCounts, error) {
	var summary taskSummaryCounts
	rows, err := s.db.QueryContext(ctx.Request.Context(), `
		SELECT
			SUM(t.status IN ('WAITING','PENDING','RUNNING')) AS active_cnt,
			SUM(t.status = 'FAILED') AS failed_cnt,
			SUM(t.status = 'CANCELLED') AS cancel_cnt,
			SUM(t.status = 'DONE') AS done_cnt,
			SUM(CASE WHEN t.status = 'FAILED' AND t.id = h.max_id AND v.id IS NOT NULL THEN 1 ELSE 0 END) AS retryable_failed
		FROM video_task t
		LEFT JOIN video_item v ON v.id = t.video_item_id
		JOIN (
			SELECT video_item_id, task_type, MAX(id) AS max_id
			FROM video_task
			WHERE (? = 0 OR video_item_id = ?)
			GROUP BY video_item_id, task_type
		) h ON h.video_item_id = t.video_item_id AND h.task_type = t.task_type
		WHERE (? = 0 OR t.video_item_id = ?)
		GROUP BY t.group_id`,
		videoID, videoID, videoID, videoID,
	)
	if err != nil {
		return summary, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var activeCnt, failedCnt, cancelCnt, doneCnt, retryableFailed sql.NullInt64
		if err := rows.Scan(&activeCnt, &failedCnt, &cancelCnt, &doneCnt, &retryableFailed); err != nil {
			return summary, err
		}
		if activeCnt.Int64 > 0 {
			summary.Processing++
			continue
		}
		summary.Terminal++
		if failedCnt.Int64 == 0 && cancelCnt.Int64 == 0 && doneCnt.Int64 > 0 {
			summary.Done++
		}
		if cancelCnt.Int64 == 0 && retryableFailed.Int64 > 0 {
			summary.Retryable++
		}
	}
	return summary, rows.Err()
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

	summary, err := s.queryTaskSummary(c, videoID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	where := " WHERE (? = 0 OR t.video_item_id = ?)"
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(DISTINCT t.group_id) FROM video_task t"+where, videoID, videoID).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if total == 0 {
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": 0, "page": page, "size": size, "summary": summary})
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
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": total, "page": page, "size": size, "summary": summary})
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
			"COALESCE(v.title, ''), COALESCE(c.name, ''), v.id IS NOT NULL, t.updated_at "+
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
			m        taskMemberView
			gid      uint64
			itemID   uint64
			errMsg   sql.NullString
			title    string
			creator  string
			hasVideo bool
			updated  time.Time
		)
		if err := rows.Scan(&m.ID, &itemID, &m.Type, &gid, &m.Status, &m.RetryCount, &errMsg, &title, &creator, &hasVideo, &updated); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if errMsg.Valid {
			m.ErrorMsg = &errMsg.String
		}
		g, ok := groups[gid]
		if !ok {
			g = &taskGroupView{GroupID: gid, VideoItemID: itemID, Title: title, CreatorName: creator, latest: updated, hasVideo: hasVideo}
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
		slotRows, serr := s.db.QueryContext(ctx, q, args...)
		if serr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		for slotRows.Next() {
			var (
				vid uint64
				typ string
				mid uint64
			)
			if err := slotRows.Scan(&vid, &typ, &mid); err != nil {
				_ = slotRows.Close()
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			current[fmt.Sprintf("%d:%s", vid, typ)] = mid
		}
		if rerr := slotRows.Err(); rerr != nil {
			_ = slotRows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		_ = slotRows.Close()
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
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size, "summary": summary})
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
		if !g.hasVideo {
			return "failed"
		}
		for _, m := range g.Members {
			if m.Status == tasks.StatusFailed && current[fmt.Sprintf("%d:%s", g.VideoItemID, m.Type)] == m.ID {
				return "failed_retryable"
			}
		}
		return "failed"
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
	if total <= 0 || partSize <= 0 {
		return 0
	}
	n := int(total / partSize)
	if total%partSize != 0 {
		n++
	}
	return n
}

func partByteSize(total, partSize int64, partNumber int) int64 {
	if total <= 0 || partSize <= 0 || partNumber < 1 {
		return 0
	}
	offset := int64(partNumber-1) * partSize
	if offset >= total {
		return 0
	}
	rem := total - offset
	if rem > partSize {
		return partSize
	}
	return rem
}

// missingParts returns ascending 1-based part numbers that are absent or do not
// match the exact expected byte length for their slot.
func missingParts(total, partSize int64, have []types.Part) []int {
	valid := make(map[int32]struct{}, len(have))
	for _, p := range have {
		if p.PartNumber == nil || p.Size == nil {
			continue
		}
		pn := int(*p.PartNumber)
		want := partByteSize(total, partSize, pn)
		if want > 0 && *p.Size == want {
			valid[*p.PartNumber] = struct{}{}
		}
	}
	count := totalParts(total, partSize)
	missing := make([]int, 0, count)
	for i := 1; i <= count; i++ {
		if _, ok := valid[int32(i)]; !ok {
			missing = append(missing, i)
		}
	}
	sort.Ints(missing)
	return missing
}

// validateCompletedParts checks that every part 1..totalParts is present with
// its exact expected byte size and a non-empty ETag, returning the pinned
// CompletedPart slice for CompleteMultipartUpload.
func validateCompletedParts(total, partSize int64, have []types.Part) ([]types.CompletedPart, int64, bool) {
	count := totalParts(total, partSize)
	if count <= 0 {
		return nil, 0, false
	}
	byNum := make(map[int]types.Part, len(have))
	for _, p := range have {
		if p.PartNumber != nil {
			byNum[int(*p.PartNumber)] = p
		}
	}
	completed := make([]types.CompletedPart, 0, count)
	var gotBytes int64
	allOK := true
	for i := 1; i <= count; i++ {
		p, ok := byNum[i]
		if !ok || p.Size == nil || p.ETag == nil || *p.ETag == "" {
			allOK = false
			continue
		}
		want := partByteSize(total, partSize, i)
		gotBytes += *p.Size
		if *p.Size != want {
			allOK = false
			continue
		}
		completed = append(completed, types.CompletedPart{
			ETag:       p.ETag,
			PartNumber: p.PartNumber,
		})
	}
	if !allOK || len(completed) != count || gotBytes != total {
		return nil, gotBytes, false
	}
	return completed, gotBytes, true
}
