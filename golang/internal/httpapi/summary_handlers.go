package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/tasks"
)

// createSummary queues a standalone SUMMARY dispatch for the video. It requires
// at least one settled subtitle track and a free summary slot.
func (s *Server) createSummary(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !s.lockVideoOrFail(c, tx, videoID) {
		return
	}

	var (
		asrVer sql.NullInt64
		ccVer  sql.NullInt64
	)
	if err := tx.QueryRowContext(ctx, "SELECT asr_ver, cc_ver FROM video_item WHERE id = ?", videoID).Scan(&asrVer, &ccVer); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if asrVer.Int64 <= 0 && ccVer.Int64 <= 0 {
		fail(c, http.StatusConflict, "no_subtitles")
		return
	}

	cur, err := tasks.CurrentRow(ctx, tx, videoID, tasks.TypeSummary, true)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if cur != nil && !tasks.IsTerminal(cur.Status) {
		fail(c, http.StatusConflict, "task_in_progress")
		return
	}

	groupID, ids, err := tasks.CreateGroup(ctx, tx, videoID, []tasks.Node{
		{Type: tasks.TypeSummary},
	})
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s.dispatchGroup(ctx, groupID)
	s.hub.Publish(videoID)
	c.JSON(http.StatusAccepted, gin.H{"group_id": groupID, "task_id": ids[tasks.TypeSummary]})
}

type summaryChapter struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Title    string  `json:"title"`
	Summary  string  `json:"summary"`
	JumpURL  string  `json:"jump_url,omitempty"`
}

type summaryPayload struct {
	OverallSummary string           `json:"overall_summary"`
	Chapters       []summaryChapter `json:"chapters"`
	SrcASRVer      int64            `json:"src_asr_ver"`
	SrcCCVer       int64            `json:"src_cc_ver"`
}

// getSummary returns the stored summary and whether its subtitle snapshot is
// older than the current versions.
func (s *Server) getSummary(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	var (
		summaryVer sql.NullInt64
		asrVer     sql.NullInt64
		ccVer      sql.NullInt64
		platform   string
		externalID string
		pageNo     int
		sourceURL  string
	)
	if err := s.db.QueryRowContext(ctx,
		"SELECT v.summary_ver, v.asr_ver, v.cc_ver, c.platform, v.external_id, v.page_no, v.source_url"+
			db.VideoJoin+" WHERE v.id = ?", videoID).
		Scan(&summaryVer, &asrVer, &ccVer, &platform, &externalID, &pageNo, &sourceURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if !summaryVer.Valid || summaryVer.Int64 <= 0 {
		c.JSON(http.StatusOK, gin.H{"available": false})
		return
	}

	key := fmt.Sprintf("content/%d/summary.%d.json", videoID, summaryVer.Int64)
	raw, err := s.blob.GetBytes(ctx, s.blob.Perm, key)
	if err != nil {
		if blob.IsNotFound(err) {
			c.JSON(http.StatusOK, gin.H{"available": false})
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	var doc summaryPayload
	if err := json.Unmarshal(raw, &doc); err != nil {
		fail(c, http.StatusInternalServerError, "decode_error")
		return
	}

	// Persisted summaries are already ordered, but older objects predate that
	// normalization; the UI renders a timeline, so sort on read as well.
	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
	})
	r := s.extractors.RendererFor(platform)
	ids := extractor.IDs{Platform: platform, ExternalID: externalID, PageNo: pageNo, RawURL: sourceURL}
	for i := range doc.Chapters {
		doc.Chapters[i].JumpURL = r.Render(ids, int(doc.Chapters[i].StartSec))
	}
	stale := doc.SrcASRVer != asrVer.Int64 || doc.SrcCCVer != ccVer.Int64
	c.JSON(http.StatusOK, gin.H{
		"available": true,
		"summary":   doc,
		"stale":     stale,
	})
}
