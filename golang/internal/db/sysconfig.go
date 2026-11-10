package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// SysConfig reads sys_config through a short-lived in-process cache. The
// database stays authoritative; the TTL bounds staleness for hot updates.
type SysConfig struct {
	db  *DB
	ttl time.Duration

	rdb *redis.Client

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

// WithRedis enables the redis-cache layer required by DESIGN_v2 §2.3. The
// in-process map remains only as the fallback when Redis is unavailable.
func (c *SysConfig) WithRedis(rdb *redis.Client) *SysConfig {
	c.rdb = rdb
	return c
}

func (c *SysConfig) redisKey(key string) string { return "upseek:cfg:" + key }

type cacheEntry struct {
	val json.RawMessage
	exp time.Time
}

func NewSysConfig(db *DB, ttl time.Duration) *SysConfig {
	return &SysConfig{db: db, ttl: ttl, cache: make(map[string]cacheEntry)}
}

func (c *SysConfig) Get(ctx context.Context, key string) (json.RawMessage, error) {
	if c.rdb != nil {
		if raw, err := c.rdb.Get(ctx, c.redisKey(key)).Bytes(); err == nil {
			return json.RawMessage(raw), nil
		}
	}
	c.mu.RLock()
	e, ok := c.cache[key]
	c.mu.RUnlock()
	if ok && time.Now().Before(e.exp) {
		// A value warmed before the Redis client was attached must still populate
		// the shared cache; otherwise the contract says redis-cache but only L1 serves.
		if c.rdb != nil {
			_ = c.rdb.Set(ctx, c.redisKey(key), []byte(e.val), c.ttl).Err()
		}
		return e.val, nil
	}

	var raw []byte
	err := c.db.QueryRowContext(ctx, "SELECT cfg_value FROM sys_config WHERE cfg_key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConfigNotFound
	}
	if err != nil {
		return nil, err
	}

	val := json.RawMessage(raw)
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, c.redisKey(key), []byte(val), c.ttl).Err()
	}
	c.mu.Lock()
	c.cache[key] = cacheEntry{val: val, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
	return val, nil
}

// Set upserts a value and refreshes the cache entry immediately.
func (c *SysConfig) Set(ctx context.Context, key string, value json.RawMessage) error {
	if _, err := c.db.ExecContext(ctx,
		"INSERT INTO sys_config (cfg_key, cfg_value) VALUES (?, ?) ON DUPLICATE KEY UPDATE cfg_value = VALUES(cfg_value)",
		key, []byte(value)); err != nil {
		return fmt.Errorf("Set: %w", err)
	}
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, c.redisKey(key), []byte(value), c.ttl).Err()
	}
	c.mu.Lock()
	c.cache[key] = cacheEntry{val: value, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
	return nil
}

// Int decodes an {"n": N} style object field; used by knobs such as search.visual.k.
func (c *SysConfig) Int(ctx context.Context, key, field string, def int) int {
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
	var n int
	if err := json.Unmarshal(v, &n); err != nil {
		return def
	}
	return n
}

// Float decodes a numeric object field such as search.visual.min_score.
func (c *SysConfig) Float(ctx context.Context, key, field string, def float64) float64 {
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
	var n float64
	if err := json.Unmarshal(v, &n); err != nil {
		return def
	}
	return n
}

type ConfigError string

func (e ConfigError) Error() string { return string(e) }

const ErrConfigNotFound = ConfigError("sys_config key not found")
