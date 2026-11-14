package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"upseek/internal/auth"
)

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (s *Server) login(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Username == "" || req.Password == "" {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	var (
		id       uint64
		username string
		hash     string
		role     string
		status   string
		created  time.Time
	)
	err := s.db.QueryRowContext(c.Request.Context(),
		"SELECT id, username, password_hash, role, status, created_at FROM sys_user WHERE username = ?", req.Username).
		Scan(&id, &username, &hash, &role, &status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if status != "ACTIVE" {
		fail(c, http.StatusForbidden, "account_disabled")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		fail(c, http.StatusUnauthorized, "invalid_credentials")
		return
	}

	sid, err := s.sess.Create(c.Request.Context(), auth.Session{UserID: id, Username: username, Role: role})
	if err != nil {
		fail(c, http.StatusInternalServerError, "session_error")
		return
	}

	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookie, sid, int(s.ttl.Seconds()), "/", "", s.cookieSecure, true)
	c.JSON(http.StatusOK, gin.H{
		"session_id": sid,
		"user": gin.H{
			"id": id, "username": username, "role": role,
			"status": status, "created_at": created.Format(time.RFC3339),
		},
	})
}

func (s *Server) logout(c *gin.Context) {
	sid, _ := c.Get("session_id")
	if id, ok := sid.(string); ok {
		_ = s.sess.Delete(c.Request.Context(), id)
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookie, "", -1, "/", "", s.cookieSecure, true)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) me(c *gin.Context) {
	sess := currentSession(c)
	var (
		status  string
		created time.Time
	)
	err := s.db.QueryRowContext(c.Request.Context(),
		"SELECT status, created_at FROM sys_user WHERE id = ?", sess.UserID).
		Scan(&status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"id": sess.UserID, "username": sess.Username, "role": sess.Role,
		"status": status, "created_at": created.Format(time.RFC3339),
	})
}

// changePassword verifies the current secret before replacing it. Other devices
// are revoked first: if Redis is unavailable the password stays unchanged, so a
// half-applied rotation cannot leave stale sessions with a new credential.
func (s *Server) changePassword(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req changePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.CurrentPassword == "" || req.NewPassword == "" {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(req.NewPassword) < 8 {
		fail(c, http.StatusBadRequest, "weak_password")
		return
	}
	if req.NewPassword == req.CurrentPassword {
		fail(c, http.StatusBadRequest, "same_password")
		return
	}

	sess := currentSession(c)
	if sess.UserID == 0 {
		fail(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	var hash string
	err := s.db.QueryRowContext(c.Request.Context(),
		"SELECT password_hash FROM sys_user WHERE id = ?", sess.UserID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)) != nil {
		fail(c, http.StatusBadRequest, "invalid_current_password")
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		fail(c, http.StatusInternalServerError, "hash_error")
		return
	}
	keep, _ := c.Get("session_id")
	keepID, _ := keep.(string)
	if keepID == "" {
		fail(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	revoked, err := s.sess.DeleteUserExcept(c.Request.Context(), sess.UserID, keepID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "session_revoke_failed")
		return
	}
	if _, err := s.db.ExecContext(c.Request.Context(),
		"UPDATE sys_user SET password_hash = ?, updated_at = NOW() WHERE id = ?", string(newHash), sess.UserID); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "revoked_sessions": revoked})
}

func (s *Server) revokeOtherSessions(c *gin.Context) {
	sess := currentSession(c)
	keep, _ := c.Get("session_id")
	keepID, _ := keep.(string)
	if sess.UserID == 0 || keepID == "" {
		fail(c, http.StatusUnauthorized, "unauthorized")
		return
	}
	revoked, err := s.sess.DeleteUserExcept(c.Request.Context(), sess.UserID, keepID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "session_revoke_failed")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "revoked_sessions": revoked})
}
