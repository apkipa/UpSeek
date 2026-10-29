package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

// getTaskLogs serves the Redis-backed stage log for one group. Writers cap the
// list at 200 entries; the query only narrows the visible tail.
func (s *Server) getTaskLogs(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("group_id"), 10, 64)
	if err != nil || groupID == 0 {
		fail(c, http.StatusBadRequest, "invalid_group_id")
		return
	}
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		if parsed, perr := strconv.Atoi(raw); perr == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 200 {
		limit = 200
	}
	entries, err := s.live.Logs(c.Request.Context(), groupID, limit)
	if err != nil {
		fail(c, http.StatusInternalServerError, "redis_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "items": entries})
}
