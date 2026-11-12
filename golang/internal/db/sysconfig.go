package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	c.store(ctx, key, val)
	return val, nil
}

// store refreshes both cache layers after the row is committed.
func (c *SysConfig) store(ctx context.Context, key string, val json.RawMessage) {
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, c.redisKey(key), []byte(val), c.ttl).Err()
	}
	c.mu.Lock()
	c.cache[key] = cacheEntry{val: val, exp: time.Now().Add(c.ttl)}
	c.mu.Unlock()
}

// drop removes both copies. Get consults redis before the table, so deleting a
// row without dropping the redis copy would keep serving it for a full TTL.
func (c *SysConfig) drop(ctx context.Context, key string) {
	if c.rdb != nil {
		_ = c.rdb.Del(ctx, c.redisKey(key)).Err()
	}
	c.mu.Lock()
	delete(c.cache, key)
	c.mu.Unlock()
}

// Set upserts a value and refreshes the cache entry immediately.
func (c *SysConfig) Set(ctx context.Context, key string, value json.RawMessage) error {
	if _, err := c.db.ExecContext(ctx,
		"INSERT INTO sys_config (cfg_key, cfg_value) VALUES (?, ?) ON DUPLICATE KEY UPDATE cfg_value = VALUES(cfg_value)",
		key, []byte(value)); err != nil {
		return fmt.Errorf("Set: %w", err)
	}
	c.store(ctx, key, value)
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

	for key, val := range upserts {
		c.store(ctx, key, val)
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

// Float decodes a numeric object field such as search.visual.min_score.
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
