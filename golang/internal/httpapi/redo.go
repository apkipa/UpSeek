package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"upseek/internal/extractor"
	"upseek/internal/orchestrator"
	"upseek/internal/providers"
	"upseek/internal/tasks"
)

// redoScopes are the static async compute closures of DESIGN_v2 §3.4.
// "media" branches by ingest_mode via redoMediaScope; "index" runs synchronously
// via Elasticsearch IndexVideoSubtitles without creating an async video_task row.
var redoScopes = map[string][]string{
	"visual":  {tasks.TypeVisual},
	"asr":     {tasks.TypeASR},
	"sprite":  {tasks.TypeSprite},
	"summary": {tasks.TypeSummary},
}

func redoMediaScope(ingestMode string) []string {
	if ingestMode == "FILE_UPLOAD" {
		return []string{tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite, tasks.TypeVisual}
	}
	return []string{tasks.TypeFetch, tasks.TypeASR, tasks.TypeSprite, tasks.TypeVisual}
}

type redoRequest struct {
	Target string `json:"target"`
}

func (s *Server) redoVideo(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req redoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx := c.Request.Context()
	if req.Target == "index" {
		s.redoSubtitleIndex(c, videoID)
		return
	}

	scope, isStatic := redoScopes[req.Target]
	if req.Target != "media" && !isStatic {
		fail(c, http.StatusBadRequest, "invalid_target")
		return
	}
	if req.Target == "summary" && !s.checkRateLimit(c, "summary") {
		return
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		sourceURL    string
		ingestMode   string
		mediaStatus  string
		ccStatus     string
		asrStatus    string
		spriteStatus string
		videoKey     string
		platform     string
	)
	err = tx.QueryRowContext(ctx,
		"SELECT v.source_url, v.ingest_mode, "+
			"v.media_status, v.cc_status, v.asr_status, v.sprite_status, v.video_key, COALESCE(c.platform, 'other') "+
			"FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id WHERE v.id = ? FOR UPDATE",
		videoID).Scan(&sourceURL, &ingestMode, &mediaStatus, &ccStatus, &asrStatus, &spriteStatus, &videoKey, &platform)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusNotFound, "video_not_found")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	var fetchPayload any
	slotCheck := scope
	switch req.Target {
	case "media":
		slotCheck = []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite, tasks.TypeVisual, tasks.TypeSummary}
		switch ingestMode {
		case "FILE_UPLOAD":
			if videoKey == "" {
				fail(c, http.StatusConflict, "media_source_unavailable")
				return
			}
			scope = redoMediaScope("FILE_UPLOAD")
		case "URL_FETCH":
			var prevPayload []byte
			_ = tx.QueryRowContext(ctx,
				"SELECT payload_json FROM video_task WHERE video_item_id = ? AND task_type = ? AND payload_json IS NOT NULL ORDER BY id DESC LIMIT 1",
				videoID, tasks.TypeFetch).Scan(&prevPayload)
			if len(prevPayload) > 0 {
				var pm map[string]any
				if json.Unmarshal(prevPayload, &pm) == nil {
					delete(pm, "out_keys")
					delete(pm, "dispatch_gen")
					if len(pm) > 0 {
						if _, ok := pm["platform"]; !ok && platform != "" && platform != "other" {
							pm["platform"] = platform
						}
						if _, ok := pm["source_url"]; !ok && sourceURL != "" {
							pm["source_url"] = sourceURL
						}
						fetchPayload = pm
					}
				}
			}
			if fetchPayload == nil {
				if sourceURL == "" {
					fail(c, http.StatusConflict, "media_source_unavailable")
					return
				}
				ext := s.extractors.For(sourceURL)
				if ext == nil || ext.Platform() == "other" {
					fail(c, http.StatusConflict, "media_source_unavailable")
					return
				}
				ids, aerr := ext.Analyze(sourceURL)
				if aerr != nil {
					fail(c, http.StatusConflict, "media_source_unavailable")
					return
				}
				fetchPayload = extractor.FetchPayload(ids, extractor.Meta{})
			}
			scope = redoMediaScope("URL_FETCH")
		default:
			fail(c, http.StatusConflict, "media_source_unavailable")
			return
		}
	case "asr":
		if mediaStatus != tasks.TrackReady {
			fail(c, http.StatusConflict, "media_not_ready")
			return
		}
		slotCheck = []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSummary}
	case "visual":
		if videoKey == "" {
			fail(c, http.StatusConflict, "media_not_ready")
			return
		}
		slotCheck = []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeVisual}
	case "sprite":
		if videoKey == "" {
			fail(c, http.StatusConflict, "media_not_ready")
			return
		}
		slotCheck = []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeSprite, tasks.TypeSummary}
	case "summary":
		if s.cfg != nil && !providers.LLMConfigured(ctx, s.cfg) {
			fail(c, http.StatusConflict, "llm_not_configured")
			return
		}
		hasSubtitles := ccStatus == tasks.TrackReady || asrStatus == tasks.TrackReady
		canVisionSprite := spriteStatus == tasks.TrackReady && s.cfg != nil && providers.LLMVisionSpriteEnabled(ctx, s.cfg)
		if !hasSubtitles && !canVisionSprite {
			fail(c, http.StatusConflict, "no_subtitles")
			return
		}
		slotCheck = []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR, tasks.TypeSprite, tasks.TypeSummary}
	}

	if busy, cerr := tasks.SlotConflict(ctx, tx, videoID, slotCheck); cerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	} else if busy != "" {
		c.JSON(http.StatusConflict, gin.H{"error": "slot_busy", "task_type": busy})
		return
	}

	nodes := redoNodes(scope, fetchPayload)
	groupID, taskIDs, err := tasks.CreateGroup(ctx, tx, videoID, nodes)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	s.dispatchGroup(context.WithoutCancel(ctx), groupID)
	if s.hub != nil {
		s.hub.Publish(videoID)
	}
	c.JSON(http.StatusCreated, gin.H{"group_id": groupID, "tasks": taskIDs})
}

func (s *Server) redoSubtitleIndex(c *gin.Context, videoID uint64) {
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
	if busy, cerr := tasks.SlotConflict(ctx, tx, videoID, []string{tasks.TypeFetch, tasks.TypeDemux, tasks.TypeASR}); cerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	} else if busy != "" {
		c.JSON(http.StatusConflict, gin.H{"error": "slot_busy", "task_type": busy})
		return
	}
	_ = tx.Rollback()

	if err := s.search.IndexVideoSubtitles(ctx, videoID, orchestrator.CurrentNormVersion); err != nil {
		fail(c, http.StatusBadGateway, "index_error")
		return
	}
	if s.hub != nil {
		s.hub.Publish(videoID)
	}
	c.JSON(http.StatusOK, gin.H{"reindexed": videoID, "norm_version": orchestrator.CurrentNormVersion})
}

func redoNodes(scope []string, fetchPayload any) []tasks.Node {
	inScope := make(map[string]bool, len(scope))
	for _, t := range scope {
		inScope[t] = true
	}
	nodes := make([]tasks.Node, 0, len(scope))
	for _, t := range scope {
		status := tasks.StatusPending
		for _, in := range tasks.InputsOf(t) {
			if inScope[in] {
				status = tasks.StatusWaiting
				break
			}
		}
		node := tasks.Node{Type: t, Status: status}
		if t == tasks.TypeFetch {
			node.Payload = fetchPayload
		}
		nodes = append(nodes, node)
	}
	return nodes
}
