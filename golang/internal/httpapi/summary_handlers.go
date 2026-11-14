package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/tasks"
)

// createSummary queues a standalone SUMMARY dispatch for the video. It requires
// at least one READY subtitle track and a free SUMMARY slot.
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
		asrStatus string
		ccStatus  string
	)
	if err := tx.QueryRowContext(ctx,
		"SELECT asr_status, cc_status FROM video_item WHERE id = ?", videoID).Scan(&asrStatus, &ccStatus); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if asrStatus != tasks.TrackReady && ccStatus != tasks.TrackReady {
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
	s.dispatchGroup(context.WithoutCancel(ctx), groupID)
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
	SrcASRHash     string           `json:"src_asr_hash"`
	SrcCCHash      string           `json:"src_cc_hash"`
}

// getSummary returns the stored CAS summary JSON and whether its source
// subtitle hashes differ from the video's current cc_hash / asr_hash.
func (s *Server) getSummary(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	var (
		summaryStatus string
		summaryHash   []byte
		asrHash       []byte
		ccHash        []byte
		platform      string
		externalID    string
		pageNo        int
		sourceURL     string
	)
	if err := s.db.QueryRowContext(ctx,
		"SELECT v.summary_status, v.summary_hash, v.asr_hash, v.cc_hash, c.platform, v.external_id, v.page_no, v.source_url"+
			db.VideoJoin+" WHERE v.id = ?", videoID).
		Scan(&summaryStatus, &summaryHash, &asrHash, &ccHash, &platform, &externalID, &pageNo, &sourceURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if summaryStatus != tasks.TrackReady || len(summaryHash) != 32 {
		c.JSON(http.StatusOK, gin.H{"available": false})
		return
	}

	raw, err := s.blob.GetBytes(ctx, blob.CASKey(cas.EncodeHex(summaryHash)))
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

	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
	})
	r := s.extractors.RendererFor(platform)
	ids := extractor.IDs{Platform: platform, ExternalID: externalID, PageNo: pageNo, RawURL: sourceURL}
	for i := range doc.Chapters {
		doc.Chapters[i].JumpURL = r.Render(ids, int(doc.Chapters[i].StartSec))
	}
	stale := doc.SrcASRHash != cas.EncodeHex(asrHash) || doc.SrcCCHash != cas.EncodeHex(ccHash)
	c.JSON(http.StatusOK, gin.H{
		"available": true,
		"summary":   doc,
		"stale":     stale,
	})
}
