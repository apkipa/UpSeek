package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// previewLimit caps one preview/selection batch (v2 leaves N open; 20 is the
// browse-page size of the creator listing).
const previewLimit = 20

type previewRequest struct {
	URL   string `json:"url"`
	Limit int    `json:"limit"`
}

// previewExtract resolves a pasted video or creator-page link into selectable
// archive candidates.
func (s *Server) previewExtract(c *gin.Context) {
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
	limit := req.Limit
	if limit <= 0 || limit > previewLimit {
		limit = previewLimit
	}
	ext := s.extractors.For(raw)
	if ext == nil || ext.Platform() == "other" {
		fail(c, http.StatusBadRequest, "unsupported_platform")
		return
	}
	items, err := ext.Preview(c.Request.Context(), raw, limit)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "extractor_error", "detail": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"platform": ext.Platform(), "limit": limit, "items": items})
}
