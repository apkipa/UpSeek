package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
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

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if cfg.Source != "" {
		log.Printf("config: %s", cfg.Source)
	} else {
		log.Printf("config: built-in defaults + environment (no %s found)", "config.yaml")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(cfg.MySQLDSN)
	if err != nil {
		log.Fatalf("mysql: %v", err)
	}
	defer database.Close()

	if err := database.Migrate(ctx); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	if err := database.BootstrapAdmin(ctx, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		log.Fatalf("bootstrap: %v", err)
	}

	core := redis.NewClient(&redis.Options{Addr: cfg.RedisCoreAddr})
	defer core.Close()
	corePingCtx, cancelCore := context.WithTimeout(ctx, 5*time.Second)
	if err := core.Ping(corePingCtx).Err(); err != nil {
		cancelCore()
		log.Fatalf("redis-core: %v", err)
	}
	cancelCore()

	storage, err := blob.New(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3PermBucket, cfg.S3TmpBucket)
	if err != nil {
		log.Fatalf("s3: %v", err)
	}

	idx, err := search.OpenIndex(cfg.BleveRoot, orchestrator.CurrentNormVersion)
	if err != nil {
		log.Fatalf("bleve: %v", err)
	}
	defer idx.Close()

	vectors := vector.New(cfg.QdrantURL)

	hub := progress.NewHub()

	cfgStore := db.NewSysConfig(database, 30*time.Second)

	if seeded, err := providers.SeedDefaults(ctx, cfgStore); err != nil {
		log.Fatalf("sys_config seed: %v", err)
	} else if len(seeded) > 0 {
		log.Printf("sys_config seeded: %v", seeded)
	}
	if visual, err := providers.LoadVisual(ctx, cfgStore); err != nil {
		log.Fatalf("visual model: %v", err)
	} else {
		log.Printf("visual model: %s (%s)", visual.Space, visual.Model.Driver)
	}
	log.Printf("summary model: %s", providers.LLMName(ctx, cfgStore))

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
					log.Printf("sweep media: %v", err)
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
		log.Fatalf("mq.endpoint (or UPSEEK_MQ_ENDPOINT) is required; set dispatch.in_process (or UPSEEK_INPROCESS_DISPATCH=1) only for single-process development")
	}
	if cfg.MQEndpoint != "" {
		rp, err := queue.NewRocketPublisher(cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		if err != nil {
			log.Fatalf("rocketmq: %v", err)
		}
		defer rp.Close()
		publisher = rp
		orch.WithPublisher(publisher)
		dispatcher.WithPublisher(publisher)
		go dispatcher.RunMQ(ctx, cfg.MQEndpoint, cfg.MQAccessKey, cfg.MQSecretKey)
		go func() {
			time.Sleep(2 * time.Second)
			recoverAndRebuild(ctx, database, orch, publisher, idx)
			pipeline.ReconcilePending(ctx, database, publisher, orch)
		}()
		log.Printf("dispatch: rocketmq %s", cfg.MQEndpoint)
	} else {
		go func() {
			recoverAndRebuild(ctx, database, orch, publisher, idx)
			go dispatcher.Run(ctx)
		}()
		log.Printf("dispatch: in-process poller")
	}
	go retention.Run(ctx, database, cfgStore, 24*time.Hour)

	cache := redis.NewClient(&redis.Options{Addr: cfg.RedisCacheAddr})
	cfgStore.WithRedis(cache)
	orch.WithDocCache(cache)
	defer cache.Close()
	// Startup work above (migrations, S3/Bleve/provider init) can easily exceed
	// five seconds; a shared deadline would turn a healthy cache into a fatal
	// startup error. Probe the cache with a fresh deadline at the point of use.
	cachePingCtx, cancelCache := context.WithTimeout(ctx, 5*time.Second)
	if err := cache.Ping(cachePingCtx).Err(); err != nil {
		cancelCache()
		log.Fatalf("redis-cache: %v", err)
	}
	cancelCache()

	searchSvc := search.NewService(idx, database, storage, cache, cfgStore)
	if n, err := searchSvc.SyncMeta(ctx); err != nil {
		log.Printf("meta index sync: %v", err)
	} else if n > 0 {
		log.Printf("meta index rebuilt: %d", n)
	}
	visualSvc := search.NewVisualService(vectors, database, cache, cfgStore, 4000)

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
			log.Fatalf("http: %v", err)
		}
	}()
	log.Printf("upseek api listening on %s", cfg.HTTPAddr)

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}
