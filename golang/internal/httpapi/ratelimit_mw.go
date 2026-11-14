package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

// checkRateLimit enforces the scoped sliding-window limit when a limiter is
// configured, writing 429 + Retry-After and returning false when exceeded.
func (s *Server) checkRateLimit(c *gin.Context, scope string) bool {
	if s.limiter == nil {
		return true
	}
	identity := c.ClientIP()
	if sess := currentSession(c); sess.UserID != 0 {
		identity = strconv.FormatUint(sess.UserID, 10)
	}
	ok, rule := s.limiter.Allow(c.Request.Context(), scope, identity)
	if !ok {
		c.Header("Retry-After", strconv.Itoa(rule.WindowSec))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
		return false
	}
	return true
}

// rateLimit counts requests per scope: authenticated calls key on the user id,
// anonymous ones (login) on the client IP.
func (s *Server) rateLimit(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !s.checkRateLimit(c, scope) {
			return
		}
		c.Next()
	}
}
