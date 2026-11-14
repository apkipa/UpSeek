package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"upseek/internal/extractor"
)

// previewLimit caps one preview/selection batch (v2 leaves N open; 20 is the
// browse-page size of the creator listing).
const previewLimit = 20

type previewRequest struct {
	URL   string `json:"url"`
	Limit int    `json:"limit"`
}

type previewItemView struct {
	extractor.PreviewItem
	ArchivedVideoID uint64 `json:"archived_video_id,omitempty"`
}

// previewExtract resolves a pasted video or creator-page link into selectable
// archive candidates, annotating already-archived entries with archived_video_id.
func (s *Server) previewExtract(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req previewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		fail(c, http.StatusBadRequest, "url_required")
		return
	}
	if !extractor.IsHTTPURL(raw) {
		fail(c, http.StatusBadRequest, "invalid_url")
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > previewLimit {
		limit = previewLimit
	}
	ext := s.extractors.For(raw)
	if ext == nil || ext.Platform() == "other" {
		fail(c, http.StatusBadRequest, "unsupported_platform")
		return
	}
	ctx := c.Request.Context()
	items, err := ext.Preview(ctx, raw, limit)
	if err != nil {
		slog.Warn("preview extract failed", "platform", ext.Platform(), "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "extractor_error", "detail": friendlyExtractorDetail(err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"platform": ext.Platform(),
		"limit":    limit,
		"items":    s.annotateArchivedPreviews(ctx, ext.Platform(), items),
	})
}

func (s *Server) annotateArchivedPreviews(ctx context.Context, platform string, items []extractor.PreviewItem) []previewItemView {
	out := make([]previewItemView, len(items))
	for i, it := range items {
		out[i] = previewItemView{PreviewItem: it}
	}
	if len(items) == 0 || s.db == nil {
		return out
	}

	seenExt := make(map[string]struct{}, len(items))
	marks := make([]string, 0, len(items))
	args := make([]any, 0, len(items)+1)
	args = append(args, platform)
	for _, it := range items {
		if it.ExternalID == "" {
			continue
		}
		if _, ok := seenExt[it.ExternalID]; ok {
			continue
		}
		seenExt[it.ExternalID] = struct{}{}
		marks = append(marks, "?")
		args = append(args, it.ExternalID)
	}
	if len(marks) == 0 {
		return out
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT v.id, v.external_id, v.part_id, v.page_no "+
			"FROM video_item v JOIN creator c ON c.id = v.creator_id "+
			"WHERE c.platform = ? AND v.external_id IN ("+strings.Join(marks, ",")+") "+
			"ORDER BY v.id DESC",
		args...)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()

	byPart := make(map[string]uint64, len(items))
	byPage := make(map[string]uint64, len(items))
	for rows.Next() {
		var (
			id     uint64
			extID  string
			partID string
			pageNo int
		)
		if rows.Scan(&id, &extID, &partID, &pageNo) != nil {
			continue
		}
		pk := extID + "\x00" + partID
		if _, exists := byPart[pk]; !exists {
			byPart[pk] = id
		}
		pg := pageNo
		if pg < 1 {
			pg = 1
		}
		pgKey := fmt.Sprintf("%s\x00%d", extID, pg)
		if _, exists := byPage[pgKey]; !exists {
			byPage[pgKey] = id
		}
	}

	for i := range out {
		it := out[i].PreviewItem
		if id, ok := byPart[it.ExternalID+"\x00"+it.PartID]; ok {
			out[i].ArchivedVideoID = id
			continue
		}
		if it.PartID == "" || it.PartID == it.ExternalID {
			pg := it.PageNo
			if pg < 1 {
				pg = 1
			}
			if id, ok := byPage[fmt.Sprintf("%s\x00%d", it.ExternalID, pg)]; ok {
				out[i].ArchivedVideoID = id
			}
		}
	}
	return out
}
