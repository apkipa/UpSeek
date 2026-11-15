package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"upseek/internal/search"
)

// maxSearchBody bounds a search body; the largest legal case is a base64 image
// query, which stays far below this.
const maxSearchBody = 16 << 20

// searchVisual routes the input shape (text, image, image+text) through the
// §5.2 instruction and queries Qdrant.
func (s *Server) searchVisual(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSearchBody)
	var req search.VisualRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	res, err := s.visual.Query(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, search.ErrBadImage) {
			fail(c, http.StatusBadRequest, "invalid_image")
			return
		}
		fail(c, http.StatusInternalServerError, "search_error")
		return
	}
	c.JSON(http.StatusOK, res)
}

// searchAll runs CPU-only heterogeneous fusion across creators, video metadata,
// and subtitle tracks without invoking visual embeddings (DESIGN_v2 §5.3).
func (s *Server) searchAll(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var req search.AllRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	res, err := s.search.QueryAll(c.Request.Context(), req)
	if err != nil {
		fail(c, http.StatusInternalServerError, "search_error")
		return
	}
	c.JSON(http.StatusOK, res)
}

// searchSubtitle scores every candidate track with the §5.1 formula and groups
// the hits by video.
func (s *Server) searchSubtitle(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var req search.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	res, err := s.search.Query(c.Request.Context(), req)
	if err != nil {
		fail(c, http.StatusInternalServerError, "search_error")
		return
	}
	c.JSON(http.StatusOK, res)
}
