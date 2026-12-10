package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"upseek/internal/auth"
	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/metrics"
	"upseek/internal/orchestrator"
	"upseek/internal/progress"
	"upseek/internal/queue"
	"upseek/internal/ratelimit"
	"upseek/internal/search"
	"upseek/internal/tasklive"
)

const sessionCookie = "upseek_session"

type Server struct {
	db             *db.DB
	cfg            *db.SysConfig
	sess           *auth.Sessions
	core           *redis.Client
	blob           *blob.Client
	search         *search.Service
	visual         *search.VisualService
	hub            *progress.Hub
	extractors     *extractor.Registry
	orch           *orchestrator.Service
	live           *tasklive.Store
	pub            queue.Publisher
	limiter        *ratelimit.Limiter
	ttl            time.Duration
	cookieSecure   bool
	trustedProxies []string
}

type HTTPOptions struct {
	CookieSecure   bool
	TrustedProxies []string
}

func New(database *db.DB, cfg *db.SysConfig, sess *auth.Sessions, core *redis.Client, bl *blob.Client, svc *search.Service, visual *search.VisualService, hub *progress.Hub, extractors *extractor.Registry, orch *orchestrator.Service, pub queue.Publisher, limiter *ratelimit.Limiter, ttl time.Duration, opts ...HTTPOptions) *Server {
	if pub == nil {
		pub = queue.NoopPublisher{}
	}
	var o HTTPOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	return &Server{
		db: database, cfg: cfg, sess: sess, core: core, blob: bl,
		search: svc, visual: visual, hub: hub, extractors: extractors,
		orch: orch, live: tasklive.New(core), pub: pub, limiter: limiter,
		ttl: ttl, cookieSecure: o.CookieSecure, trustedProxies: o.TrustedProxies,
	}
}

// requestLogger never prints raw Cookie/Authorization values; only their
// presence is recorded (§2.3). Every request gets an id that is echoed back in
// the response and attached to each record it writes, so one request can be
// followed across the lines it produced.
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		id := newRequestID()
		c.Writer.Header().Set("X-Request-Id", id)
		c.Next()
		presence := func(v string) string {
			if v == "" {
				return "-"
			}
			return "***"
		}
		slog.Info("http request",
			"request_id", id,
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"dur_ms", time.Since(start).Milliseconds(),
			"auth", presence(c.GetHeader("Authorization")),
			"cookie", presence(c.GetHeader("Cookie")),
		)
	}
}

// middlewares is the handler chain every request runs. requestLogger is the
// outer one: a panic unwinds through Context.Next, so a logger nested inside the
// recovery would lose the access record for the one request that crashed.
func metricsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/metrics" {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()
		metrics.ObserveHTTP(c.Request.Method, c.FullPath(), c.Writer.Status(), time.Since(start))
	}
}

func middlewares() []gin.HandlerFunc {
	return []gin.HandlerFunc{requestLogger(), metricsMiddleware(), recoveryLogger()}
}

// recoveryLogger keeps a panic in the same log stream: gin.Recovery logs a
// coloured plain-text block through its own stdlib logger, so the writer is nil
// and the record below is the only output.
func recoveryLogger() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, recovered any) {
		slog.Error("panic recovered",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"panic", fmt.Sprint(recovered),
			"stack", string(debug.Stack()),
		)
		if !c.Writer.Written() {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		c.Abort()
	})
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) Router() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(middlewares()...)
	// ClientIP must reflect the TCP peer unless explicit reverse-proxy CIDRs/IPs
	// were configured (the login limiter keys on ClientIP).
	if err := r.SetTrustedProxies(s.trustedProxies); err != nil {
		slog.Warn("invalid http.trusted_proxies, falling back to untrusted", "err", err)
		_ = r.SetTrustedProxies(nil)
	}

	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", s.readyz)
	r.GET("/metrics", gin.WrapH(metrics.Handler()))

	v1 := r.Group("/api/v1")
	v1.POST("/auth/login", s.rateLimit("login"), s.login)

	authed := v1.Group("", s.requireAuth())
	authed.POST("/auth/logout", s.logout)
	authed.GET("/auth/me", s.me)
	authed.POST("/auth/password", s.changePassword)
	authed.POST("/auth/sessions/revoke-others", s.revokeOtherSessions)
	authed.GET("/creators", s.requireRole("VIEWER"), s.listCreators)
	authed.POST("/creators", s.requireRole("MEMBER"), s.createCreator)
	authed.GET("/creators/:id", s.requireRole("VIEWER"), s.getCreator)
	authed.GET("/videos", s.requireRole("VIEWER"), s.listVideos)
	authed.GET("/videos/:id", s.requireRole("VIEWER"), s.getVideo)
	authed.POST("/videos", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.createVideo)
	authed.DELETE("/videos/:id", s.requireRole("ADMIN"), s.deleteVideo)

	authed.POST("/uploads/init", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.uploadInit)
	authed.POST("/uploads/:session_id/parts", s.requireRole("MEMBER"), s.uploadSignParts)
	authed.POST("/uploads/:session_id/complete", s.requireRole("MEMBER"), s.uploadComplete)
	authed.DELETE("/uploads/:session_id", s.requireRole("MEMBER"), s.uploadAbort)

	authed.GET("/tasks", s.requireRole("MEMBER"), s.listTasks)
	authed.GET("/tasks/events", s.requireRole("MEMBER"), s.taskEvents)
	authed.POST("/tasks/cleanup", s.requireRole("MEMBER"), s.cleanupTasks)
	authed.POST("/tasks/retry-failed", s.requireRole("MEMBER"), s.retryFailedTasks)
	authed.GET("/tasks/:group_id/logs", s.requireRole("MEMBER"), s.getTaskLogs)
	authed.POST("/tasks/:group_id/retry", s.requireRole("MEMBER"), s.retryTaskGroup)
	authed.POST("/tasks/:group_id/cancel", s.requireRole("MEMBER"), s.cancelTaskGroup)
	authed.DELETE("/tasks/:group_id", s.requireRole("MEMBER"), s.deleteTaskGroup)
	authed.POST("/search/all", s.requireRole("VIEWER"), s.rateLimit("search"), s.searchAll)
	authed.POST("/search/subtitle", s.requireRole("VIEWER"), s.rateLimit("search"), s.searchSubtitle)
	authed.POST("/search/visual", s.requireRole("VIEWER"), s.rateLimit("search"), s.searchVisual)

	authed.POST("/extract/preview", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.previewExtract)
	authed.GET("/users", s.requireRole("ADMIN"), s.listUsers)
	authed.POST("/users", s.requireRole("ADMIN"), s.createUser)
	authed.PATCH("/users/:id", s.requireRole("ADMIN"), s.updateUser)
	authed.DELETE("/users/:id", s.requireRole("ADMIN"), s.deleteUser)
	authed.GET("/config/sys", s.requireRole("ADMIN"), s.listSysConfig)
	authed.PATCH("/config/sys", s.requireRole("ADMIN"), s.patchSysConfig)
	authed.GET("/config/ai", s.requireRole("ADMIN"), s.getAIConfig)
	authed.PUT("/config/ai/:name", s.requireRole("ADMIN"), s.putAIConfig)
	authed.POST("/config/ai/:name/test", s.requireRole("ADMIN"), s.testAIConfig)
	authed.POST("/config/ai/:name/models", s.requireRole("ADMIN"), s.listAIModels)
	authed.POST("/videos/:id/redo", s.requireRole("MEMBER"), s.redoVideo)
	authed.POST("/videos/:id/summary", s.requireRole("MEMBER"), s.rateLimit("summary"), s.createSummary)
	authed.GET("/videos/:id/summary", s.requireRole("VIEWER"), s.getSummary)
	authed.GET("/videos/:id/events", s.requireRole("VIEWER"), s.videoEvents)
	authed.GET("/videos/:id/snapshot", s.requireRole("VIEWER"), s.videoSnapshot)
	return r
}

// readyz reports dependency health; the inference services are optional at
// startup because they run on a different host.
func (s *Server) readyz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()

	out := gin.H{"mysql": "ok", "redis_core": "ok", "elasticsearch": "ok"}
	status := http.StatusOK
	if err := s.db.PingContext(ctx); err != nil {
		out["mysql"] = err.Error()
		status = http.StatusServiceUnavailable
	}
	if err := s.core.Ping(ctx).Err(); err != nil {
		out["redis_core"] = err.Error()
		status = http.StatusServiceUnavailable
	}
	if s.search != nil {
		if err := s.search.Ping(ctx); err != nil {
			out["elasticsearch"] = err.Error()
			status = http.StatusServiceUnavailable
		}
	}
	out["ready"] = status == http.StatusOK
	c.JSON(status, out)
}

func (s *Server) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		id, _ := c.Cookie(sessionCookie)
		if id == "" {
			if h := c.GetHeader("Authorization"); strings.HasPrefix(h, "Bearer ") {
				id = strings.TrimPrefix(h, "Bearer ")
			}
		}
		sess, err := s.sess.Get(c.Request.Context(), id)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Set("session", sess)
		c.Set("session_id", id)
		c.Next()
	}
}

func (s *Server) requireRole(min string) gin.HandlerFunc {
	return func(c *gin.Context) {
		sess := currentSession(c)
		if auth.RoleRank(sess.Role) < auth.RoleRank(min) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			return
		}
		c.Next()
	}
}

func currentSession(c *gin.Context) auth.Session {
	v, _ := c.Get("session")
	sess, _ := v.(auth.Session)
	return sess
}

func fail(c *gin.Context, status int, code string) {
	c.JSON(status, gin.H{"error": code})
}

func (s *Server) presignGet(key string, now time.Time) string {
	if s.blob == nil || key == "" {
		return ""
	}
	return s.blob.PresignGet(key, now)
}
