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
	"upseek/internal/db"
	"upseek/internal/providers"
	"upseek/internal/tasks"
)

// createSummary queues a standalone SUMMARY dispatch for the video. It requires
// an active LLM model, either a READY subtitle track or a READY sprite pack with
// a vision-enabled LLM (summary.sprite.max_sheets > 0), and a free SUMMARY slot.
func (s *Server) createSummary(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if s.cfg != nil && !providers.LLMConfigured(ctx, s.cfg) {
		fail(c, http.StatusConflict, "llm_not_configured")
		return
	}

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
		asrStatus    string
		ccStatus     string
		spriteStatus string
	)
	if err := tx.QueryRowContext(ctx,
		"SELECT asr_status, cc_status, sprite_status FROM video_item WHERE id = ?", videoID).Scan(&asrStatus, &ccStatus, &spriteStatus); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	hasSubtitles := asrStatus == tasks.TrackReady || ccStatus == tasks.TrackReady
	canVisionSprite := spriteStatus == tasks.TrackReady && s.cfg != nil && providers.LLMVisionSpriteEnabled(ctx, s.cfg)
	if !hasSubtitles && !canVisionSprite {
		fail(c, http.StatusConflict, "no_subtitles")
		return
	}

	summaryConflicts := []string{tasks.TypeSummary, tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite}
	if busy, cerr := tasks.SlotConflict(ctx, tx, videoID, summaryConflicts); cerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	} else if busy != "" {
		if busy == tasks.TypeSummary {
			fail(c, http.StatusConflict, "task_in_progress")
		} else {
			c.JSON(http.StatusConflict, gin.H{"error": "slot_busy", "task_type": busy})
		}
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

type storedSummaryDoc struct {
	OverallSummary string           `json:"overall_summary"`
	Chapters       []summaryChapter `json:"chapters"`
	SrcASRKey      string           `json:"src_asr_key"`
	SrcCCKey       string           `json:"src_cc_key"`
	SrcSpriteKey   string           `json:"src_sprite_key,omitempty"`
}

type summaryView struct {
	OverallSummary string           `json:"overall_summary"`
	Chapters       []summaryChapter `json:"chapters"`
}

// getSummary returns the stored S3 summary JSON and whether its source
// subtitle keys differ from the video's current cc_key / asr_key.
func (s *Server) getSummary(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	var (
		summaryStatus string
		summaryKey    string
		asrKey        string
		ccKey         string
		spriteKey     string
		platform      string
		sourceURL     string
	)
	if err := s.db.QueryRowContext(ctx,
		"SELECT v.summary_status, v.summary_key, v.asr_key, v.cc_key, v.sprite_key, c.platform, v.source_url"+
			db.VideoJoin+" WHERE v.id = ?", videoID).
		Scan(&summaryStatus, &summaryKey, &asrKey, &ccKey, &spriteKey, &platform, &sourceURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if summaryStatus != tasks.TrackReady || summaryKey == "" {
		c.JSON(http.StatusOK, gin.H{"available": false})
		return
	}

	raw, err := s.blob.GetBytes(ctx, summaryKey)
	if err != nil {
		if blob.IsNotFound(err) {
			c.JSON(http.StatusOK, gin.H{"available": false})
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	var doc storedSummaryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		fail(c, http.StatusInternalServerError, "decode_error")
		return
	}

	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
	})
	for i := range doc.Chapters {
		doc.Chapters[i].JumpURL = s.extractors.RenderURL(platform, sourceURL, int(doc.Chapters[i].StartSec))
	}
	stale := doc.SrcASRKey != asrKey || doc.SrcCCKey != ccKey || (doc.SrcSpriteKey != "" && doc.SrcSpriteKey != spriteKey)
	c.JSON(http.StatusOK, gin.H{
		"available": true,
		"summary": summaryView{
			OverallSummary: doc.OverallSummary,
			Chapters:       doc.Chapters,
		},
		"stale": stale,
	})
}
