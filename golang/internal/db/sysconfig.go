package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"upseek/internal/metrics"
)

// InvalidateChannel is the shared redis-core Pub/Sub channel used by both Java
// and Go control-plane instances to evict L1 sys_config entries immediately on write.
const InvalidateChannel = "upseek:cfg:invalidate"

// redisNullSentinel is stored as standard JSON "null" in redis-cache L2 when a
// managed sys_config key has no DB row, preventing cache penetration across both
// Go and Java instances (all real sys_config values are JSON objects).
const redisNullSentinel = "null"

const cfgPubSubHealthCheckInterval = 10 * time.Second

// SysConfig reads sys_config through a two-level cache (in-process L1 ->
// redis-cache L2 -> MySQL) with per-key singleflight anti-breakdown, JSON "null"
// L2 negative caching, and redis-core Pub/Sub invalidation with full L1 eviction
// on reconnect so disconnect windows never leave stale values.
type SysConfig struct {
	db  *DB
	ttl time.Duration

	rdb  *redis.Client // redis-cache L2
	core *redis.Client // redis-core Pub/Sub invalidation
	sf   singleflight.Group

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

// WithRedis enables the redis-cache L2 layer required by DESIGN_v2 §2.3.
func (c *SysConfig) WithRedis(rdb *redis.Client) *SysConfig {
	c.rdb = rdb
	return c
}

// WithPubSub enables cross-instance L1 eviction over redis-core Pub/Sub
// (upseek:cfg:invalidate). On any reconnect after a disconnect, the entire
// local L1 map is cleared to self-heal missed invalidations.
func (c *SysConfig) WithPubSub(ctx context.Context, core *redis.Client) *SysConfig {
	if c == nil || core == nil {
		return c
	}
	c.core = core
	ps := core.Subscribe(ctx, InvalidateChannel)
	ch := ps.ChannelWithSubscriptions(redis.WithChannelHealthCheckInterval(cfgPubSubHealthCheckInterval))

	go func() {
		<-ctx.Done()
		_ = ps.Close()
	}()
	go func() {
		defer func() { _ = ps.Close() }()
		subscribedOnce := false
		for msg := range ch {
			switch v := msg.(type) {
			case *redis.Subscription:
				if v.Kind == "subscribe" {
					if subscribedOnce {
						metrics.IncPubSubReconnect(InvalidateChannel)
						slog.Info("sys_config pubsub reconnected, clearing local L1 cache", "channel", InvalidateChannel)
						c.InvalidateAllLocal()
					}
					subscribedOnce = true
				}
			case *redis.Message:
				c.handleInvalidatePayload(v.Payload)
			}
		}
	}()
	return c
}

func (c *SysConfig) handleInvalidatePayload(payload string) {
	key := strings.TrimSpace(payload)
	if key == "" {
		return
	}
	if key == "*" {
		c.InvalidateAllLocal()
		return
	}
	c.evictLocal(key)
}

func (c *SysConfig) evictLocal(key string) {
	c.mu.Lock()
	delete(c.cache, key)
	c.mu.Unlock()
}

// InvalidateAllLocal clears the entire in-process L1 cache.
func (c *SysConfig) InvalidateAllLocal() {
	c.mu.Lock()
	clear(c.cache)
	c.mu.Unlock()
}

func (c *SysConfig) publishInvalidate(key string) {
	if c.core == nil || key == "" {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.core.Publish(pubCtx, InvalidateChannel, key).Err(); err != nil {
		slog.Debug("sys_config invalidate publish failed", "key", key, "err", err)
	}
}

func (c *SysConfig) redisKey(key string) string { return "upseek:cfg:" + key }

type cacheEntry struct {
	val    json.RawMessage
	absent bool
	exp    time.Time
}

func NewSysConfig(db *DB, ttl time.Duration) *SysConfig {
	return &SysConfig{db: db, ttl: ttl, cache: make(map[string]cacheEntry)}
}

func (c *SysConfig) Get(ctx context.Context, key string) (json.RawMessage, error) {
	if val, hit, absent := c.getLocal(key); hit {
		if absent {
			return nil, ErrConfigNotFound
		}
		return val, nil
	}

	v, err, _ := c.sf.Do(key, func() (any, error) {
		if val, hit, absent := c.getLocal(key); hit {
			if absent {
				return nil, ErrConfigNotFound
			}
			return val, nil
		}
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()

		if c.rdb != nil {
			if raw, err := c.rdb.Get(loadCtx, c.redisKey(key)).Bytes(); err == nil {
				if strings.TrimSpace(string(raw)) == redisNullSentinel {
					c.putLocalAbsent(key)
					return nil, ErrConfigNotFound
				}
				val := json.RawMessage(raw)
				c.putLocal(key, val)
				return val, nil
			}
		}

		var raw []byte
		err := c.db.QueryRowContext(loadCtx, "SELECT cfg_value FROM sys_config WHERE cfg_key = ?", key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			c.storeAbsent(loadCtx, key)
			return nil, ErrConfigNotFound
		}
		if err != nil {
			return nil, err
		}

		val := json.RawMessage(raw)
		c.store(loadCtx, key, val)
		return val, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(json.RawMessage), nil
}

func (c *SysConfig) getLocal(key string) (json.RawMessage, bool, bool) {
	c.mu.RLock()
	e, ok := c.cache[key]
	c.mu.RUnlock()
	if ok && time.Now().Before(e.exp) {
		return e.val, true, e.absent
	}
	return nil, false, false
}

func (c *SysConfig) putLocal(key string, val json.RawMessage) {
	c.mu.Lock()
	c.cache[key] = cacheEntry{val: val, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
}

func (c *SysConfig) putLocalAbsent(key string) {
	c.mu.Lock()
	c.cache[key] = cacheEntry{absent: true, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
}

// store populates both cache layers on a cache miss read.
func (c *SysConfig) store(ctx context.Context, key string, val json.RawMessage) {
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, c.redisKey(key), []byte(val), c.ttl).Err()
	}
	c.putLocal(key, val)
}

// storeAbsent caches a JSON "null" sentinel in L2 and absent flag in L1 to
// prevent repeated DB hits for unset default config keys.
func (c *SysConfig) storeAbsent(ctx context.Context, key string) {
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, c.redisKey(key), redisNullSentinel, c.ttl).Err()
	}
	c.putLocalAbsent(key)
}

// drop invalidates both L2 (redis-cache) and local L1, forgets any in-flight
// singleflight load, and broadcasts cross-node L1 eviction on redis-core Pub/Sub.
func (c *SysConfig) drop(ctx context.Context, key string) {
	if c.rdb != nil {
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = c.rdb.Del(delCtx, c.redisKey(key)).Err()
		cancel()
	}
	c.sf.Forget(key)
	c.evictLocal(key)
	c.publishInvalidate(key)
}

// Set upserts a value and invalidates L2 + cross-node L1 caches immediately.
func (c *SysConfig) Set(ctx context.Context, key string, value json.RawMessage) error {
	if _, err := c.db.ExecContext(ctx,
		"INSERT INTO sys_config (cfg_key, cfg_value) VALUES (?, ?) ON DUPLICATE KEY UPDATE cfg_value = VALUES(cfg_value)",
		key, []byte(value)); err != nil {
		return fmt.Errorf("Set: %w", err)
	}
	c.drop(ctx, key)
	return nil
}

// StoredConfig is a row as written. The row itself is only readable through
// Rows: the caches hold values, so "never configured" and updated_at are
// invisible there.
type StoredConfig struct {
	Value     json.RawMessage
	UpdatedAt time.Time
}

// Rows reads the stored rows for keys, bypassing both cache layers. The
// management surface needs row presence and updated_at, which the caches do not
// carry; its read volume is one page load.
func (c *SysConfig) Rows(ctx context.Context, keys []string) (map[string]StoredConfig, error) {
	out := make(map[string]StoredConfig, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	marks := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		marks[i] = "?"
		args[i] = k
	}
	rows, err := c.db.QueryContext(ctx,
		"SELECT cfg_key, cfg_value, updated_at FROM sys_config WHERE cfg_key IN ("+strings.Join(marks, ", ")+")", args...)
	if err != nil {
		return nil, fmt.Errorf("Rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			key string
			raw []byte
			at  time.Time
		)
		if err := rows.Scan(&key, &raw, &at); err != nil {
			return nil, fmt.Errorf("Rows: %w", err)
		}
		out[key] = StoredConfig{Value: json.RawMessage(raw), UpdatedAt: at}
	}
	return out, rows.Err()
}

// Patch applies upserts and resets in one transaction and only then refreshes
// the caches: a rolled-back write must not leave a value the database rejected,
// and a reset must drop the cached copy or readers keep the old value for a
// full TTL.
func (c *SysConfig) Patch(ctx context.Context, upserts map[string]json.RawMessage, resets []string) error {
	if len(upserts) == 0 && len(resets) == 0 {
		return nil
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("Patch: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if len(upserts) > 0 {
		stmt, err := tx.PrepareContext(ctx,
			"INSERT INTO sys_config (cfg_key, cfg_value) VALUES (?, ?) ON DUPLICATE KEY UPDATE cfg_value = VALUES(cfg_value)")
		if err != nil {
			return fmt.Errorf("Patch: prepare: %w", err)
		}
		defer func() { _ = stmt.Close() }()
		for key, val := range upserts {
			if _, err := stmt.ExecContext(ctx, key, []byte(val)); err != nil {
				return fmt.Errorf("Patch: upsert %s: %w", key, err)
			}
		}
	}
	if len(resets) > 0 {
		marks := make([]string, len(resets))
		args := make([]any, len(resets))
		for i, k := range resets {
			marks[i] = "?"
			args[i] = k
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sys_config WHERE cfg_key IN ("+strings.Join(marks, ", ")+")", args...); err != nil {
			return fmt.Errorf("Patch: reset: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("Patch: commit: %w", err)
	}

	for key := range upserts {
		c.drop(ctx, key)
	}
	for _, key := range resets {
		c.drop(ctx, key)
	}
	return nil
}

func readField[T any](ctx context.Context, c *SysConfig, key, field string, def T) T {
	raw, err := c.Get(ctx, key)
	if err != nil {
		return def
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return def
	}
	v, ok := m[field]
	if !ok {
		return def
	}
	var out T
	if err := json.Unmarshal(v, &out); err != nil {
		return def
	}
	return out
}

// Int decodes an {"n": N} style object field; used by knobs such as search.visual.k.
func (c *SysConfig) Int(ctx context.Context, key, field string, def int) int {
	return readField(ctx, c, key, field, def)
}

// Float decodes a floating-point object field from sys_config.
func (c *SysConfig) Float(ctx context.Context, key, field string, def float64) float64 {
	return readField(ctx, c, key, field, def)
}

// Bool decodes a boolean object field such as summary.auto's enabled.
func (c *SysConfig) Bool(ctx context.Context, key, field string, def bool) bool {
	return readField(ctx, c, key, field, def)
}

// String decodes a string object field such as extractor.bilibili's sessdata.
func (c *SysConfig) String(ctx context.Context, key, field string, def string) string {
	return readField(ctx, c, key, field, def)
}

type ConfigError string

func (e ConfigError) Error() string { return string(e) }

const ErrConfigNotFound = ConfigError("sys_config key not found")
