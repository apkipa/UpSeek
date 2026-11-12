package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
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

func openRedis(addrOrURL string) (*redis.Client, error) {
	if strings.Contains(addrOrURL, "://") {
		opts, err := redis.ParseURL(addrOrURL)
		if err != nil {
			return nil, err
		}
		return redis.NewClient(opts), nil
	}
	return redis.NewClient(&redis.Options{Addr: addrOrURL}), nil
}

func main() {
	// Install an env-seeded logger first so config load errors still format cleanly,
	// then re-install once config.yaml + UPSEEK_LOG_* are merged.
	logging.New(logging.FromEnv())

	cfg, err := config.Load()
	if err != nil {
		fail("config", "err", err)
	}
	logging.New(logging.Config{Level: cfg.LogLevel, Format: cfg.LogFormat})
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

	core, err := openRedis(cfg.RedisCoreAddr)
	if err != nil {
		fail("redis-core url", "err", err)
	}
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

	vectors := vector.New(cfg.QdrantURL, cfg.QdrantAPIKey)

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
		return cfgStore.String(ctx, "extractor.bilibili", "sessdata", "")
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

	// Transport switch: explicit dispatch.in_process wins even when config.yaml
	// carries a default mq.endpoint so `UPSEEK_DISPATCH_IN_PROCESS=1 ./upseek`
	// works out of the box. When in_process is false, mq.endpoint is mandatory.
	var publisher queue.Publisher = queue.NoopPublisher{}
	if cfg.InProcessDispatch {
		go func() {
			recoverAndRebuild(ctx, database, orch, publisher, idx)
			go dispatcher.Run(ctx)
		}()
		slog.Info("dispatch mode", "mode", "in-process")
	} else if cfg.MQEndpoint != "" {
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
		fail("mq.endpoint (or UPSEEK_MQ_ENDPOINT) is required; set dispatch.in_process (or UPSEEK_DISPATCH_IN_PROCESS=1) only for single-process development")
	}
	go retention.Run(ctx, database, cfgStore, 24*time.Hour)

	cache, err := openRedis(cfg.RedisCacheAddr)
	if err != nil {
		fail("redis-cache url", "err", err)
	}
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

	searchSvc := search.NewService(idx, database, storage, cache, cfgStore, extractors)
	if n, err := searchSvc.SyncMeta(ctx); err != nil {
		slog.Error("meta index sync", "err", err)
	} else if n > 0 {
		slog.Info("meta index rebuilt", "docs", n)
	}
	visualSvc := search.NewVisualService(vectors, database, cache, cfgStore, extractors, search.DefaultVisualK)

	sessions := auth.NewSessions(core, cfg.SessionTTL)
	limiter := ratelimit.New(core, cfgStore)
	srv := httpapi.New(database, cfgStore, sessions, core, storage, searchSvc, visualSvc, hub, extractors, orch, publisher, limiter, cfg.SessionTTL, httpapi.HTTPOptions{
		CookieSecure:   cfg.HTTPCookieSecure,
		TrustedProxies: cfg.HTTPTrustedProxies,
	})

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
