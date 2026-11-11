package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/redis/go-redis/v9"

	"upseek/internal/auth"
	"upseek/internal/blob"
	"upseek/internal/config"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/httpapi"
	"upseek/internal/logging"
	"upseek/internal/orchestrator"
	"upseek/internal/pipeline"
	"upseek/internal/progress"
	"upseek/internal/providers"
	"upseek/internal/queue"
	"upseek/internal/ratelimit"
	"upseek/internal/retention"
	"upseek/internal/search"
	"upseek/internal/tasklive"
	"upseek/internal/vector"
)

// recoverAndRebuild runs the startup repairs before any fresh dispatch: stale
// RUNNING rows fail first so the conflict gate stays truthful, then items whose
// subtitle index predates CurrentNormVersion get a new INDEX record.
func recoverAndRebuild(ctx context.Context, database *db.DB, orch *orchestrator.Service, publisher queue.Publisher, idx bleve.Index) {
	pipeline.RecoverStale(ctx, database, orch)
	count, err := idx.DocCount()
	pipeline.RebuildIndexes(ctx, database, publisher, orch, err == nil && count == 0)
}

// fail reports a startup error and exits: main cannot unwind, and a
// half-initialized process must not keep serving.
func fail(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

func main() {
	logging.New(logging.FromEnv())

	cfg, err := config.Load()
	if err != nil {
		fail("config", "err", err)
	}
	if cfg.Source != "" {
		slog.Info("config loaded", "source", cfg.Source)
	} else {
		slog.Warn("config.yaml missing, using built-in defaults and environment")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(cfg.MySQLDSN)
	if err != nil {
		fail("mysql", "err", err)
	}
	defer func() { _ = database.Close() }()

	if err := database.Migrate(ctx); err != nil {
		fail("migrate", "err", err)
	}
	if err := database.BootstrapAdmin(ctx, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		fail("bootstrap", "err", err)
	}

	core := redis.NewClient(&redis.Options{Addr: cfg.RedisCoreAddr})
	defer func() { _ = core.Close() }()
	corePingCtx, cancelCore := context.WithTimeout(ctx, 5*time.Second)
	if err := core.Ping(corePingCtx).Err(); err != nil {
		cancelCore()
		fail("redis-core", "err", err)
	}
	cancelCore()

	storage, err := blob.New(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3PermBucket, cfg.S3TmpBucket)
	if err != nil {
		fail("s3", "err", err)
	}

	idx, err := search.OpenIndex(cfg.BleveRoot, orchestrator.CurrentNormVersion)
	if err != nil {
		fail("bleve", "err", err)
	}
	defer func() { _ = idx.Close() }()

	vectors := vector.New(cfg.QdrantURL)

	hub := progress.NewHub()

	cfgStore := db.NewSysConfig(database, 30*time.Second)

	if seeded, err := providers.SeedDefaults(ctx, cfgStore); err != nil {
		fail("sys_config seed", "err", err)
	} else if len(seeded) > 0 {
		slog.Info("sys_config seeded", "rows", seeded)
	}
	if visual, err := providers.LoadVisual(ctx, cfgStore); err != nil {
		fail("visual model", "err", err)
	} else {
		slog.Info("visual model", "space", visual.Space, "driver", visual.Model.Driver)
	}
	slog.Info("summary model", "name", providers.LLMName(ctx, cfgStore))

	// Platform credentials live in sys_config and are read through its 30s cache,
	// so editing extractor.bilibili takes effect without a restart (§2.3).
	bilibili := extractor.NewBilibiliDynamic(func() string {
		raw, err := cfgStore.Get(ctx, "extractor.bilibili")
		if err != nil {
			return ""
		}
		var m struct {
			Sessdata string `json:"sessdata"`
		}
		if json.Unmarshal(raw, &m) != nil {
			return ""
		}
		return m.Sessdata
	})
	youtube := extractor.NewYouTube(cfg.YtDLP)
	extractors := extractor.NewRegistry([]extractor.Extractor{bilibili, youtube}, nil)

	orch := orchestrator.New(database.DB, storage)
	dispatcher := pipeline.New(database, storage, orch, idx, vectors, cfgStore, hub, extractors).WithTaskLive(tasklive.New(core))

	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if videos, err := orch.FailStalledMedia(ctx); err != nil {
					slog.Error("sweep stalled media", "err", err)
				} else {
					for _, videoID := range videos {
						hub.Publish(videoID)
					}
				}
			}
		}
	}()

	// Transport switch: with a RocketMQ endpoint the row CAS stays the claim
	// primitive, but dispatch travels as messages instead of polling. An empty
	// endpoint is only valid for the explicit single-process dev poller; otherwise
	// startup fails instead of silently dropping broker retry/DLQ/lease semantics.
	var publisher queue.Publisher = queue.NoopPublisher{}
	if cfg.MQEndpoint == "" && !cfg.InProcessDispatch {
		fail("mq.endpoint (or UPSEEK_MQ_ENDPOINT) is required; set dispatch.in_process (or UPSEEK_INPROCESS_DISPATCH=1) only for single-process development")
	}
	if cfg.MQEndpoint != "" {
		rp, err := queue.NewRocketPublisher(cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		if err != nil {
			fail("rocketmq", "err", err)
		}
		defer func() { _ = rp.Close() }()
		publisher = rp
		orch.WithPublisher(publisher)
		dispatcher.WithPublisher(publisher)
		go dispatcher.RunMQ(ctx, cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		go func() {
			time.Sleep(2 * time.Second)
			recoverAndRebuild(ctx, database, orch, publisher, idx)
			pipeline.ReconcilePending(ctx, database, publisher, orch)
		}()
		slog.Info("dispatch mode", "mq", cfg.MQEndpoint)
	} else {
		go func() {
			recoverAndRebuild(ctx, database, orch, publisher, idx)
			go dispatcher.Run(ctx)
		}()
		slog.Info("dispatch mode", "mode", "in-process")
	}
	go retention.Run(ctx, database, cfgStore, 24*time.Hour)

	cache := redis.NewClient(&redis.Options{Addr: cfg.RedisCacheAddr})
	cfgStore.WithRedis(cache)
	orch.WithDocCache(cache)
	defer func() { _ = cache.Close() }()
	// Startup work above (migrations, S3/Bleve/provider init) can easily exceed
	// five seconds; a shared deadline would turn a healthy cache into a fatal
	// startup error. Probe the cache with a fresh deadline at the point of use.
	cachePingCtx, cancelCache := context.WithTimeout(ctx, 5*time.Second)
	if err := cache.Ping(cachePingCtx).Err(); err != nil {
		cancelCache()
		fail("redis-cache", "err", err)
	}
	cancelCache()

	searchSvc := search.NewService(idx, database, storage, cache, cfgStore)
	if n, err := searchSvc.SyncMeta(ctx); err != nil {
		slog.Error("meta index sync", "err", err)
	} else if n > 0 {
		slog.Info("meta index rebuilt", "docs", n)
	}
	visualSvc := search.NewVisualService(vectors, database, cache, cfgStore, search.DefaultVisualK)

	sessions := auth.NewSessions(core, cfg.SessionTTL)
	limiter := ratelimit.New(core, cfgStore)
	srv := httpapi.New(database, cfgStore, sessions, core, storage, searchSvc, visualSvc, hub, extractors, orch, publisher, limiter, cfg.SessionTTL)

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fail("http", "err", err)
		}
	}()
	slog.Info("api listening", "addr", cfg.HTTPAddr)

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "err", err)
	}
}
