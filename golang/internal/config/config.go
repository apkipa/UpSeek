package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	kmaps "github.com/knadh/koanf/maps"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/v2"
)

// Config holds process-level wiring. Runtime knobs live in sys_config instead;
// everything here is bootstrap-only. Precedence is built-in defaults <
// config.yaml < UPSEEK_* environment variables (DESIGN_v2 §2.4).
type Config struct {
	// Role selects process responsibilities: "all" (default, Master + stateless
	// Worker in one binary), "master" (HTTP + orchestrator + GC), or "worker"
	// (stateless MQ/S3 compute only, zero DB/Redis/ES/Qdrant connections).
	Role string `koanf:"role"`

	HTTPAddr           string   `koanf:"http.addr"`
	HTTPCookieSecure   bool     `koanf:"http.cookie_secure"`
	HTTPTrustedProxies []string `koanf:"http.trusted_proxies"`

	LogLevel  string `koanf:"log.level"`
	LogFormat string `koanf:"log.format"`

	MySQLDSN string `koanf:"mysql.dsn"`

	RedisCoreAddr  string `koanf:"redis.core_addr"`
	RedisCacheAddr string `koanf:"redis.cache_addr"`

	S3Endpoint       string `koanf:"s3.endpoint"`
	S3PublicEndpoint string `koanf:"s3.public_endpoint"`
	S3AccessKey      string `koanf:"s3.access_key"`
	S3SecretKey      string `koanf:"s3.secret_key"`
	S3Region         string `koanf:"s3.region"`
	S3Bucket         string `koanf:"s3.bucket"`

	QdrantURL    string `koanf:"qdrant.url"`
	QdrantAPIKey string `koanf:"qdrant.api_key"`
	ESURL        string `koanf:"es.url"`
	ESUsername   string `koanf:"es.username"`
	ESPassword   string `koanf:"es.password"`

	// YtDLP is the yt-dlp binary used by the YouTube extractor.
	YtDLP string `koanf:"ytdlp"`

	MQEndpoint  string `koanf:"mq.endpoint"`
	MQAccessKey string `koanf:"mq.access_key"`
	MQSecretKey string `koanf:"mq.secret_key"`

	// InProcessDispatch is an explicit single-process development escape hatch.
	// Without it an empty MQ endpoint is a startup error, so a deployment cannot
	// silently lose the broker's retry/DLQ/lease guarantees (§3.1.4, §6.3).
	InProcessDispatch bool `koanf:"dispatch.in_process"`

	AdminUsername string `koanf:"admin.username"`
	AdminPassword string `koanf:"admin.password"`

	SessionTTL time.Duration `koanf:"session.ttl"`

	// Source is the config file that was loaded, or empty when only built-in
	// defaults and environment overrides were used.
	Source string `koanf:"-"`
}

const defaultPath = "config.yaml"

// knownSections lists the top-level YAML sections (plus single-word "role" and
// "ytdlp") owned by Config so unrelated UPSEEK_* test/probe variables are ignored.
var knownSections = map[string]bool{
	"role":     true,
	"http":     true,
	"log":      true,
	"mysql":    true,
	"redis":    true,
	"s3":       true,
	"qdrant":   true,
	"es":       true,
	"ytdlp":    true,
	"mq":       true,
	"dispatch": true,
	"admin":    true,
	"session":  true,
}

// Load reads bootstrap configuration in this order: built-in defaults, then the
// config file, then UPSEEK_* environment overrides. An explicitly selected file
// must exist; the default config.yaml is optional so env-only deployments keep
// working.
func Load() (Config, error) {
	k := koanf.New(".")
	if err := k.Load(confmap.Provider(defaultMap(), "."), nil); err != nil {
		return Config{}, fmt.Errorf("load defaults: %w", err)
	}

	path := os.Getenv("UPSEEK_CONFIG")
	explicit := path != ""
	if !explicit {
		path = defaultPath
	}

	var source string
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) || explicit {
			return Config{}, fmt.Errorf("config file %q: %w", path, err)
		}
	} else {
		// A section header with all children commented out (e.g. "s3:\n  # ...")
		// parses as map[string]any{"s3": nil} in YAML; keep existing section
		// defaults instead of letting nil overwrite the sub-map.
		if err := k.Load(rawbytes.Provider(data), yaml.Parser(), koanf.WithMergeFunc(func(src, dest map[string]any) error {
			for key, val := range src {
				if val == nil {
					if _, isSection := dest[key].(map[string]any); isSection {
						delete(src, key)
					}
				}
			}
			kmaps.Merge(src, dest)
			return nil
		})); err != nil {
			return Config{}, fmt.Errorf("config file %q: %w", path, err)
		}
		source = path
	}

	if err := k.Load(env.Provider(".", env.Opt{
		Prefix:        "UPSEEK_",
		TransformFunc: transformEnv,
	}), nil); err != nil {
		return Config{}, fmt.Errorf("environment config: %w", err)
	}

	var cfg Config
	decCfg := &mapstructure.DecoderConfig{
		TagName:          "koanf",
		Result:           &cfg,
		ErrorUnused:      true,
		WeaklyTypedInput: false,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			boolDecodeHook,
			durationDecodeHook,
			stringSliceDecodeHook,
		),
	}
	if err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag:           "koanf",
		FlatPaths:     true,
		DecoderConfig: decCfg,
	}); err != nil {
		return Config{}, err
	}

	if err := validate(&cfg); err != nil {
		return Config{}, err
	}
	cfg.Source = source
	return cfg, nil
}

func defaultMap() map[string]any {
	return map[string]any{
		"role": "all",

		"http.addr":          ":8090",
		"http.cookie_secure": false,

		"log.level":  "info",
		"log.format": "json",

		// The DATETIME columns hold UTC wall-clock, written by CURRENT_TIMESTAMP
		// and NOW, and the API renders that same value as UTC (loc=UTC). The
		// session time zone is pinned to +00:00 so this holds whatever the
		// server's system or global zone is: the app must not inherit the
		// database container's clock configuration.
		"mysql.dsn": "root:upseek@tcp(127.0.0.1:3307)/upseek?parseTime=true&charset=utf8mb4&collation=utf8mb4_0900_ai_ci&loc=UTC&time_zone=%27%2B00%3A00%27",

		"redis.core_addr":  "127.0.0.1:6380",
		"redis.cache_addr": "127.0.0.1:6381",

		"s3.endpoint":        "http://127.0.0.1:8333",
		"s3.public_endpoint": "",
		"s3.access_key":      "upseek",
		"s3.secret_key":      "upseeksecret",
		"s3.region":          "us-east-1",
		"s3.bucket":          "upseek",

		"qdrant.url":     "http://127.0.0.1:6333",
		"qdrant.api_key": "",
		"es.url":         "http://127.0.0.1:9200",
		"es.username":    "",
		"es.password":    "",

		"ytdlp": "yt-dlp",

		"mq.endpoint":   "",
		"mq.access_key": "",
		"mq.secret_key": "",

		"dispatch.in_process": false,

		"admin.username": "admin",
		"admin.password": "",

		"session.ttl": 7 * 24 * time.Hour,
	}
}

// transformEnv maps UPSEEK_<SECTION>_<FIELD> onto <section>.<field> by
// splitting only on the first underscore so snake_case field names (such as
// s3.access_key or dispatch.in_process) map without special-case tables.
func transformEnv(k, v string) (string, any) {
	if k == "UPSEEK_CONFIG" {
		return "", nil
	}
	rest := strings.ToLower(strings.TrimPrefix(k, "UPSEEK_"))
	if rest == "ytdlp" || rest == "role" {
		return rest, v
	}
	sec, field, ok := strings.Cut(rest, "_")
	if !ok || field == "" || !knownSections[sec] {
		return "", nil
	}
	return sec + "." + field, v
}

func boolDecodeHook(from, to reflect.Type, data any) (any, error) {
	if to.Kind() != reflect.Bool || from.Kind() != reflect.String {
		return data, nil
	}
	return parseBool(data.(string))
}

func durationDecodeHook(from, to reflect.Type, data any) (any, error) {
	if to != reflect.TypeFor[time.Duration]() {
		return data, nil
	}
	switch v := data.(type) {
	case time.Duration:
		return v, nil
	case int:
		return time.Duration(v) * time.Second, nil
	case int64:
		return time.Duration(v) * time.Second, nil
	case string:
		return parseDuration(v)
	default:
		return data, nil
	}
}

func stringSliceDecodeHook(from, to reflect.Type, data any) (any, error) {
	if to != reflect.TypeFor[[]string]() || from.Kind() != reflect.String {
		return data, nil
	}
	s := strings.TrimSpace(data.(string))
	if s == "" {
		return []string(nil), nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func validate(cfg *Config) error {
	cfg.Role = strings.ToLower(strings.TrimSpace(cfg.Role))
	switch cfg.Role {
	case "all", "master", "worker":
	default:
		return fmt.Errorf("role: unsupported role %q (want all, master, or worker)", cfg.Role)
	}
	if cfg.Role == "worker" && cfg.InProcessDispatch {
		return fmt.Errorf("dispatch.in_process cannot be enabled when role=worker")
	}
	cfg.S3Endpoint = strings.TrimSpace(cfg.S3Endpoint)
	if cfg.S3Endpoint == "" {
		return fmt.Errorf("s3.endpoint must not be empty")
	}
	if u, err := url.Parse(cfg.S3Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("s3.endpoint: invalid http(s) URL %q", cfg.S3Endpoint)
	}
	if strings.TrimSpace(cfg.S3Bucket) == "" {
		return fmt.Errorf("s3.bucket must not be empty")
	}
	cfg.S3PublicEndpoint = strings.TrimRight(strings.TrimSpace(cfg.S3PublicEndpoint), "/")
	if cfg.S3PublicEndpoint != "" {
		u, err := url.Parse(cfg.S3PublicEndpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("s3.public_endpoint: invalid http(s) URL %q", cfg.S3PublicEndpoint)
		}
		if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("s3.public_endpoint: must be a bare scheme://host[:port] origin without path, query, fragment, or userinfo (%q)", cfg.S3PublicEndpoint)
		}
	}
	cfg.ESURL = strings.TrimRight(strings.TrimSpace(cfg.ESURL), "/")
	if cfg.Role != "worker" {
		if cfg.ESURL == "" {
			return fmt.Errorf("es.url must not be empty")
		}
		if u, err := url.Parse(cfg.ESURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("es.url: invalid http(s) URL %q", cfg.ESURL)
		}
	}
	if cfg.SessionTTL <= 0 {
		return fmt.Errorf("session.ttl must be positive")
	}
	if strings.TrimSpace(cfg.AdminUsername) == "" {
		return fmt.Errorf("admin.username must not be empty")
	}
	if cfg.AdminPassword != "" && len(cfg.AdminPassword) < 8 {
		return fmt.Errorf("admin.password must be at least 8 characters when set")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.LogLevel)) {
	case "", "debug", "info", "warn", "warning", "error":
	default:
		return fmt.Errorf("log.level: unsupported level %q", cfg.LogLevel)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.LogFormat)) {
	case "", "json", "text":
	default:
		return fmt.Errorf("log.format: unsupported format %q", cfg.LogFormat)
	}
	return nil
}

func parseBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", v)
	}
}

func parseDuration(v string) (time.Duration, error) {
	if v == "" {
		return 0, fmt.Errorf("invalid duration %q", v)
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("invalid duration %q", v)
}
