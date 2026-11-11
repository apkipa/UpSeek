package ratelimit

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"upseek/internal/db"
)

// Limiter is a fixed-window counter per (scope, identity). The window length is
// also the key TTL, so the counter resets exactly when the window ends.
type Limiter struct {
	rdb *redis.Client
	cfg *db.SysConfig
}

// incrementAndExpire is atomic: without it a crash between INCR and EXPIRE
// would leave a key that never resets.
var script = redis.NewScript(`local v = redis.call('INCR', KEYS[1])
if v == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end
return v`)

type Rule struct {
	Limit     int
	WindowSec int
}

// Defaults is the unconfigured rule per scope; the management API reports
// these numbers as each ratelimit key's default.
var Defaults = map[string]Rule{
	"login":   {Limit: 20, WindowSec: 60},
	"search":  {Limit: 60, WindowSec: 60},
	"ingest":  {Limit: 10, WindowSec: 60},
	"summary": {Limit: 5, WindowSec: 60},
}

func New(rdb *redis.Client, cfg *db.SysConfig) *Limiter {
	return &Limiter{rdb: rdb, cfg: cfg}
}

// Rule reads sys_config ratelimit.{scope} and falls back to the defaults.
func (l *Limiter) Rule(ctx context.Context, scope string) Rule {
	rule, ok := Defaults[scope]
	if !ok {
		rule = Rule{Limit: 60, WindowSec: 60}
	}
	key := "ratelimit." + scope
	rule.Limit = l.cfg.Int(ctx, key, "limit", rule.Limit)
	rule.WindowSec = l.cfg.Int(ctx, key, "window_sec", rule.WindowSec)
	if rule.WindowSec <= 0 {
		rule.WindowSec = 60
	}
	return rule
}

// Allow increments the counter and reports whether the caller is still inside
// the limit. Errors fail open: a broken limiter must not take the API down.
func (l *Limiter) Allow(ctx context.Context, scope, identity string) (bool, Rule) {
	rule := l.Rule(ctx, scope)
	if rule.Limit <= 0 {
		return true, rule
	}
	key := fmt.Sprintf("upseek:ratelimit:%s:%s", scope, identity)
	n, err := script.Run(ctx, l.rdb, []string{key}, rule.WindowSec).Int64()
	if err != nil {
		return true, rule
	}
	return n <= int64(rule.Limit), rule
}
