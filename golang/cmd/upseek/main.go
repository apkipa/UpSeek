package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"upseek/internal/auth"
	"upseek/internal/blob"
	"upseek/internal/config"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/httpapi"
	"upseek/internal/logging"
	"upseek/internal/metrics"
	"upseek/internal/objgc"
	"upseek/internal/orchestrator"
	"upseek/internal/progress"
	"upseek/internal/providers"
	"upseek/internal/queue"
	"upseek/internal/ratelimit"
	"upseek/internal/retention"
	"upseek/internal/search"
	"upseek/internal/tasklive"
	"upseek/internal/vector"
	"upseek/internal/worker"
)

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

func runWorkerOnly(ctx context.Context, cfg config.Config) {
	if cfg.MQEndpoint == "" {
		fail("mq.endpoint (or UPSEEK_MQ_ENDPOINT) is required when role=worker")
	}
	storage, err := blob.New(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3Bucket)
	if err != nil {
		fail("s3", "err", err)
	}
	rp, err := queue.NewRocketPublisher(cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
	if err != nil {
		fail("rocketmq", "err", err)
	}
	defer func() { _ = rp.Close() }()

	extractors := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
		extractor.NewYouTube(cfg.YtDLP),
	}, nil)

	rpcAddr := strings.TrimSpace(os.Getenv("UPSEEK_EXTRACTOR_ADDR"))
	if rpcAddr == "" {
		rpcAddr = "127.0.0.1:8103"
	}
	var rpcServer *http.Server
	var rpcLn net.Listener
	if rpcAddr != "off" && rpcAddr != "disabled" {
		ln, lerr := net.Listen("tcp", rpcAddr)
		if lerr != nil {
			fail("extractor rpc listen", "addr", rpcAddr, "err", lerr)
		}
		rpcLn = ln
		rpcServer = &http.Server{
			Addr:              rpcAddr,
			Handler:           extractor.NewRPCServer(cfg.YtDLP).Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	worker.New(storage, rp, extractors).RunMQ(ctx, cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)

	if rpcServer != nil && rpcLn != nil {
		go func() {
			if err := rpcServer.Serve(rpcLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("extractor rpc server failed", "addr", rpcAddr, "err", err)
			}
		}()
		slog.Info("extractor rpc listening", "addr", rpcAddr)
	}

	slog.Info("stateless worker running", "mq", cfg.MQEndpoint, "bucket", cfg.S3Bucket)
	<-ctx.Done()
	if rpcServer != nil {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = rpcServer.Shutdown(sctx)
	}
}

func main() {
	logging.New(logging.FromEnv())

	cfg, err := config.Load()
	if err != nil {
		fail("config", "err", err)
	}
	logging.New(logging.Config{Level: cfg.LogLevel, Format: cfg.LogFormat})
	if cfg.Source != "" {
		slog.Info("config loaded", "source", cfg.Source, "role", cfg.Role)
	} else {
		slog.Warn("config.yaml missing, using built-in defaults and environment", "role", cfg.Role)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.Role == "worker" {
		runWorkerOnly(ctx, cfg)
		return
	}

	if cfg.Role == "master" && cfg.InProcessDispatch {
		fail("dispatch.in_process requires role=all because role=master runs no local workers")
	}
	if !cfg.InProcessDispatch && cfg.MQEndpoint == "" {
		fail("mq.endpoint (or UPSEEK_MQ_ENDPOINT) is required; set dispatch.in_process (or UPSEEK_DISPATCH_IN_PROCESS=1) with role=all only for single-process development")
	}

	database, err := db.Open(cfg.MySQLDSN)
	if err != nil {
		fail("mysql", "err", err)
	}
	defer func() { _ = database.Close() }()
	metrics.RegisterDB(database.DB)

	storage, err := blob.New(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3Bucket)
	if err != nil {
		fail("s3", "err", err)
	}
	storage.WithPublicEndpoint(cfg.S3PublicEndpoint)

	if err := database.Migrate(ctx, storage); err != nil {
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

	cache, err := openRedis(cfg.RedisCacheAddr)
	if err != nil {
		fail("redis-cache url", "err", err)
	}
	defer func() { _ = cache.Close() }()
	cachePingCtx, cancelCache := context.WithTimeout(ctx, 5*time.Second)
	if err := cache.Ping(cachePingCtx).Err(); err != nil {
		cancelCache()
		fail("redis-cache", "err", err)
	}
	cancelCache()

	idx := search.NewESIndex(cfg.ESURL, cfg.ESUsername, cfg.ESPassword, orchestrator.CurrentNormVersion)
	defer func() { _ = idx.Close() }()
	if err := idx.EnsureIndices(ctx); err != nil {
		slog.Warn("es ensure indices failed (will retry lazily)", "err", err)
	}

	vectors := vector.New(cfg.QdrantURL, cfg.QdrantAPIKey)
	hub := progress.NewHub().WithRedis(ctx, core)
	live := tasklive.New(core)

	cfgStore := db.NewSysConfig(database, 30*time.Second).WithRedis(cache).WithPubSub(ctx, core)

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

	bilibili := extractor.NewBilibiliDynamic(func() string {
		return cfgStore.String(ctx, "extractor.bilibili", "sessdata", "")
	})
	youtube := extractor.NewYouTube(cfg.YtDLP)
	extractors := extractor.NewRegistry([]extractor.Extractor{bilibili, youtube}, nil)

	searchSvc := search.NewService(idx, database, storage, cache, cfgStore, extractors)
	if n, err := searchSvc.SyncMeta(ctx); err != nil {
		slog.Error("meta index sync", "err", err)
	} else if n > 0 {
		slog.Info("meta index rebuilt", "docs", n)
	}
	visualSvc := search.NewVisualService(vectors, database, cache, cfgStore, extractors, search.DefaultVisualK).WithBlob(storage)

	orch := orchestrator.New(database.DB, storage).
		WithDocCache(cache).
		WithSearchIndex(idx).
		WithVectors(vectors).
		WithSysConfig(cfgStore).
		WithHub(hub).
		WithTaskLive(live)

	workerExtractors := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
		extractor.NewYouTube(cfg.YtDLP),
	}, nil)

	startupRepair := func() {
		orch.RecoverStale(ctx)
		if n, err := searchSvc.SyncSubtitles(ctx, orchestrator.CurrentNormVersion); err != nil {
			slog.Error("subtitle index sync", "err", err)
		} else if n > 0 {
			slog.Info("subtitle index synced", "videos", n)
		}
		orch.ReconcilePending(ctx)
	}

	var publisher queue.Publisher
	if cfg.InProcessDispatch {
		mem := queue.NewMemoryTransport(64)
		defer mem.Close()
		publisher = mem
		orch.WithPublisher(mem)
		orch.RunMemory(ctx, mem)
		worker.New(storage, mem, workerExtractors).RunMemory(ctx, mem)
		go func() {
			orch.ResetInProcessRunning(ctx)
			startupRepair()
		}()
		slog.Info("dispatch mode", "mode", "in-process", "role", cfg.Role)
	} else {
		rp, err := queue.NewRocketPublisher(cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		if err != nil {
			fail("rocketmq", "err", err)
		}
		defer func() { _ = rp.Close() }()
		publisher = rp
		orch.WithPublisher(rp)
		orch.RunMQ(ctx, cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		if cfg.Role == "all" {
			worker.New(storage, rp, workerExtractors).RunMQ(ctx, cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		}
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			startupRepair()
		}()
		slog.Info("dispatch mode", "mq", cfg.MQEndpoint, "role", cfg.Role)
	}

	go orch.RunRecoverStale(ctx, 5*time.Minute)
	go objgc.RunGC(ctx, database.DB, storage, 1*time.Minute)
	go retention.Run(ctx, database, cfgStore, 24*time.Hour, retention.Hooks{Live: live, Hub: hub})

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
	hub.Close()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "err", err)
	}
}
