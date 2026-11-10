package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"upseek/internal/tasks"
)

// redoScopes are the static closures of DESIGN_v2 §3.3.1, entry node first.
// SUMMARY belongs to no other closure.
var redoScopes = map[string][]string{
	"media":   {tasks.TypeMedia, tasks.TypeFrames, tasks.TypeASR, tasks.TypeVisual, tasks.TypeIndex},
	"visual":  {tasks.TypeFrames, tasks.TypeVisual},
	"asr":     {tasks.TypeASR, tasks.TypeIndex},
	"index":   {tasks.TypeIndex},
	"summary": {tasks.TypeSummary},
}

type redoRequest struct {
	Target string `json:"target"`
}

// redoVideo appends a fresh dispatch group for one artefact entry point. The
// video row lock serializes the slot check against concurrent dispatch.
func (s *Server) redoVideo(c *gin.Context) {
	videoID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || videoID == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return
	}
	var req redoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	scope, ok := redoScopes[req.Target]
	if !ok {
		fail(c, http.StatusBadRequest, "invalid_target")
		return
	}

	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		sourceURL  string
		ingestMode string
	)
	err = tx.QueryRowContext(ctx,
		"SELECT source_url, ingest_mode FROM video_item WHERE id = ? FOR UPDATE", videoID).Scan(&sourceURL, &ingestMode)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusNotFound, "video_not_found")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	var mediaPayload any
	if req.Target == "media" {
		// Re-fetching needs a platform source. Local uploads have none and 补传
		// is out of scope (§3.2), so this entry point stays closed for them.
		if ingestMode != "URL_FETCH" || sourceURL == "" {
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
		mediaPayload = map[string]any{
			"driver":   "fetch",
			"platform": ext.Platform(),
			"bvid":     ids.BVID,
			"cid":      ids.PartID,
			"page_no":  ids.PageNo,
		}
	}

	if busy, cerr := tasks.SlotConflict(ctx, tx, videoID, scope); cerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	} else if busy != "" {
		c.JSON(http.StatusConflict, gin.H{"error": "slot_busy", "task_type": busy})
		return
	}

	nodes := redoNodes(scope, mediaPayload)

	groupID, taskIDs, err := tasks.CreateGroup(ctx, tx, videoID, nodes)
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
	c.JSON(http.StatusCreated, gin.H{"group_id": groupID, "tasks": taskIDs})
}

// redoNodes materializes one closure. In-scope inputs have no verdict yet at
// creation time, so only nodes whose inputs all live outside the set start
// PENDING; the rest wait for their in-scope parents (§3.1.3①).
func redoNodes(scope []string, mediaPayload any) []tasks.Node {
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
		if t == tasks.TypeMedia {
			node.Payload = mediaPayload
		}
		nodes = append(nodes, node)
	}
	return nodes
}
