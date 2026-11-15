package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"
)

type userView struct {
	ID        uint64 `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
}

type createUserRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type updateUserRequest struct {
	Status         string `json:"status"`
	Role           string `json:"role"`
	Password       string `json:"password"`
	RevokeSessions bool   `json:"revoke_sessions"`
}

func validRole(role string) bool {
	switch role {
	case "ADMIN", "MEMBER", "VIEWER":
		return true
	}
	return false
}

func (s *Server) listUsers(c *gin.Context) {
	page := intParam(c, "page", 1)
	size := intParam(c, "size", 20)
	if size < 1 || size > 100 {
		size = 20
	}
	offset := (page - 1) * size
	if offset < 0 {
		offset = 0
	}
	q := strings.TrimSpace(c.Query("q"))
	where, args := "", []any{}
	if q != "" {
		where = ` WHERE username LIKE ? ESCAPE '\\'`
		args = append(args, "%"+escapeSQLLike(q)+"%")
	}
	var total int
	if err := s.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM sys_user"+where, args...).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	rows, err := s.db.QueryContext(c.Request.Context(),
		"SELECT id, username, role, status, created_at FROM sys_user"+where+" ORDER BY id LIMIT ? OFFSET ?",
		append(args, size, offset)...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	items := make([]userView, 0, size)
	for rows.Next() {
		var (
			u       userView
			created time.Time
		)
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.Status, &created); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		u.CreatedAt = created.Format(time.RFC3339)
		items = append(items, u)
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

func (s *Server) createUser(c *gin.Context) {
	var req createUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || len(username) > 64 {
		fail(c, http.StatusBadRequest, "invalid_username")
		return
	}
	if len(req.Password) < 8 {
		fail(c, http.StatusBadRequest, "weak_password")
		return
	}
	role := strings.ToUpper(strings.TrimSpace(req.Role))
	if role == "" {
		role = "MEMBER"
	}
	if !validRole(role) {
		fail(c, http.StatusBadRequest, "invalid_role")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(c, http.StatusInternalServerError, "hash_error")
		return
	}
	res, err := s.db.ExecContext(c.Request.Context(),
		"INSERT INTO sys_user (username, password_hash, role, status) VALUES (?, ?, ?, 'ACTIVE')",
		username, string(hash), role)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			fail(c, http.StatusConflict, "username_taken")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	id, _ := res.LastInsertId()
	c.JSON(http.StatusCreated, gin.H{"id": uint64(id), "username": username, "role": role, "status": "ACTIVE"})
}

func (s *Server) updateUser(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return
	}
	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	status := strings.ToUpper(strings.TrimSpace(req.Status))
	role := strings.ToUpper(strings.TrimSpace(req.Role))
	if status == "" && role == "" && req.Password == "" && !req.RevokeSessions {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if status != "" && status != "ACTIVE" && status != "DISABLED" {
		fail(c, http.StatusBadRequest, "invalid_status")
		return
	}
	if role != "" && !validRole(role) {
		fail(c, http.StatusBadRequest, "invalid_role")
		return
	}
	if req.Password != "" && len(req.Password) < 8 {
		fail(c, http.StatusBadRequest, "weak_password")
		return
	}
	var passwordHash string
	if req.Password != "" {
		hash, herr := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if herr != nil {
			fail(c, http.StatusInternalServerError, "hash_error")
			return
		}
		passwordHash = string(hash)
	}

	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var oldStatus, oldRole string
	if err := tx.QueryRowContext(ctx,
		"SELECT status, role FROM sys_user WHERE id = ? FOR UPDATE", id).Scan(&oldStatus, &oldRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	statusChanged := status != "" && status != oldStatus
	roleChanged := role != "" && role != oldRole
	if sess := currentSession(c); sess.UserID != 0 && sess.UserID == id {
		if statusChanged && status == "DISABLED" {
			fail(c, http.StatusBadRequest, "cannot_disable_self")
			return
		}
		if roleChanged {
			fail(c, http.StatusBadRequest, "cannot_change_own_role")
			return
		}
		if req.RevokeSessions {
			fail(c, http.StatusBadRequest, "cannot_revoke_self")
			return
		}
		// Self-service rotation requires the current secret; the admin reset
		// endpoint has no such proof and must not become a second path.
		if req.Password != "" {
			fail(c, http.StatusBadRequest, "use_account_password")
			return
		}
	}

	if statusChanged {
		if _, err := tx.ExecContext(ctx, "UPDATE sys_user SET status = ? WHERE id = ?", status, id); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}
	if roleChanged {
		if _, err := tx.ExecContext(ctx, "UPDATE sys_user SET role = ? WHERE id = ?", role, id); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}
	passwordChanged := req.Password != ""
	if passwordChanged {
		if _, err := tx.ExecContext(ctx, "UPDATE sys_user SET password_hash = ? WHERE id = ?", passwordHash, id); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	// Only a real disable or authority change invalidates existing sessions;
	// saving an unchanged row must not log the target user out.
	if (statusChanged && status == "DISABLED") || roleChanged || passwordChanged || req.RevokeSessions {
		s.revokeUserSessions(ctx, id)
	}
	actualStatus, actualRole := oldStatus, oldRole
	if statusChanged {
		actualStatus = status
	}
	if roleChanged {
		actualRole = role
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "status": actualStatus, "role": actualRole})
}

// revokeUserSessions detaches from the request context: the browser may close
// immediately after a user-management action, but Redis revocation must land.
func (s *Server) revokeUserSessions(ctx context.Context, id uint64) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = s.sess.DeleteUser(revokeCtx, id)
}

func (s *Server) deleteUser(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return
	}
	if sess := currentSession(c); sess.UserID != 0 && sess.UserID == id {
		fail(c, http.StatusBadRequest, "cannot_delete_self")
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var role, status string
	if err := tx.QueryRowContext(ctx,
		"SELECT role, status FROM sys_user WHERE id = ? FOR UPDATE", id).Scan(&role, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(c, http.StatusNotFound, "not_found")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if role == "ADMIN" && status == "ACTIVE" {
		var admins int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_user WHERE role = 'ADMIN' AND status = 'ACTIVE'").Scan(&admins); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if admins <= 1 {
			fail(c, http.StatusConflict, "last_admin")
			return
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sys_user WHERE id = ?", id); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s.revokeUserSessions(ctx, id)
	c.JSON(http.StatusOK, gin.H{"deleted": id})
}
