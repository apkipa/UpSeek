package httpapi

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"upseek/internal/auth"
	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/orchestrator"
	"upseek/internal/progress"
	"upseek/internal/queue"
	"upseek/internal/ratelimit"
	"upseek/internal/search"
	"upseek/internal/tasklive"
)

const sessionCookie = "upseek_session"

type Server struct {
	db         *db.DB
	cfg        *db.SysConfig
	sess       *auth.Sessions
	core       *redis.Client
	blob       *blob.Client
	search     *search.Service
	visual     *search.VisualService
	hub        *progress.Hub
	extractors *extractor.Registry
	orch       *orchestrator.Service
	live       *tasklive.Store
	pub        queue.Publisher
	limiter    *ratelimit.Limiter
	ttl        time.Duration
}

func New(database *db.DB, cfg *db.SysConfig, sess *auth.Sessions, core *redis.Client, bl *blob.Client, svc *search.Service, visual *search.VisualService, hub *progress.Hub, extractors *extractor.Registry, orch *orchestrator.Service, pub queue.Publisher, limiter *ratelimit.Limiter, ttl time.Duration) *Server {
	if pub == nil {
		pub = queue.NoopPublisher{}
	}
	return &Server{db: database, cfg: cfg, sess: sess, core: core, blob: bl, search: svc, visual: visual, hub: hub, extractors: extractors, orch: orch, live: tasklive.New(core), pub: pub, limiter: limiter, ttl: ttl}
}

// requestLogger never prints raw Cookie/Authorization values; only their
// presence is recorded (§2.3).
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		mask := func(v string) string {
			if v == "" {
				return "-"
			}
			return "***"
		}
		log.Printf("%s %s %d %s auth=%s cookie=%s", c.Request.Method, c.Request.URL.Path,
			c.Writer.Status(), time.Since(start), mask(c.GetHeader("Authorization")), mask(c.GetHeader("Cookie")))
	}
}

func (s *Server) Router() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), requestLogger())
	// ClientIP must reflect the TCP peer, not a spoofable X-Forwarded-For
	// (the login limiter keys on it).
	_ = r.SetTrustedProxies(nil)

	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", s.readyz)

	v1 := r.Group("/api/v1")
	v1.POST("/auth/login", s.rateLimit("login"), s.login)

	authed := v1.Group("", s.requireAuth())
	authed.POST("/auth/logout", s.logout)
	authed.GET("/auth/me", s.me)
	authed.POST("/auth/password", s.changePassword)
	authed.POST("/auth/sessions/revoke-others", s.revokeOtherSessions)
	authed.GET("/creators", s.requireRole("VIEWER"), s.listCreators)
	authed.GET("/creators/:id", s.requireRole("VIEWER"), s.getCreator)
	authed.GET("/creators/:id/avatar", s.requireRole("VIEWER"), s.getCreatorAvatar)
	authed.GET("/tags", s.requireRole("VIEWER"), s.listTags)
	authed.GET("/videos", s.requireRole("VIEWER"), s.listVideos)
	authed.GET("/videos/:id", s.requireRole("VIEWER"), s.getVideo)
	authed.GET("/videos/:id/cover", s.requireRole("VIEWER"), s.getCover)
	authed.POST("/videos", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.createVideo)
	authed.DELETE("/videos/:id", s.requireRole("ADMIN"), s.deleteVideo)

	authed.POST("/videos/:id/upload/init", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.uploadInit)
	authed.PUT("/videos/:id/upload/chunks/:idx", s.requireRole("MEMBER"), s.uploadChunk)
	authed.POST("/videos/:id/upload/complete", s.requireRole("MEMBER"), s.uploadComplete)

	authed.GET("/tasks", s.requireRole("MEMBER"), s.listTasks)
	authed.GET("/tasks/:group_id/logs", s.requireRole("MEMBER"), s.getTaskLogs)
	authed.POST("/tasks/:group_id/retry", s.requireRole("MEMBER"), s.retryTaskGroup)
	authed.POST("/tasks/:group_id/cancel", s.requireRole("MEMBER"), s.cancelTaskGroup)
	authed.DELETE("/tasks/:group_id", s.requireRole("MEMBER"), s.deleteTaskGroup)
	authed.POST("/search/subtitle", s.requireRole("VIEWER"), s.rateLimit("search"), s.searchSubtitle)
	authed.POST("/search/visual", s.requireRole("VIEWER"), s.rateLimit("search"), s.searchVisual)

	authed.POST("/extract/preview", s.requireRole("MEMBER"), s.rateLimit("ingest"), s.previewExtract)
	authed.GET("/users", s.requireRole("ADMIN"), s.listUsers)
	authed.POST("/users", s.requireRole("ADMIN"), s.createUser)
	authed.PATCH("/users/:id", s.requireRole("ADMIN"), s.updateUser)
	authed.DELETE("/users/:id", s.requireRole("ADMIN"), s.deleteUser)
	authed.GET("/config/sys/:key", s.requireRole("ADMIN"), s.getSysConfig)
	authed.PUT("/config/sys/:key", s.requireRole("ADMIN"), s.putSysConfig)
	authed.GET("/config/ai", s.requireRole("ADMIN"), s.getAIConfig)
	authed.PUT("/config/ai/:name", s.requireRole("ADMIN"), s.putAIConfig)
	authed.POST("/config/ai/:name/test", s.requireRole("ADMIN"), s.testAIConfig)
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

	out := gin.H{"mysql": "ok", "redis_core": "ok"}
	status := http.StatusOK
	if err := s.db.PingContext(ctx); err != nil {
		out["mysql"] = err.Error()
		status = http.StatusServiceUnavailable
	}
	if err := s.core.Ping(ctx).Err(); err != nil {
		out["redis_core"] = err.Error()
		status = http.StatusServiceUnavailable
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
