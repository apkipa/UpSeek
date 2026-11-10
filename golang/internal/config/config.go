package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
)

// Config holds process-level wiring. Runtime knobs live in sys_config instead;
// everything here is bootstrap-only. The default source is config.yaml, with
// environment variables as deployment overrides.
type Config struct {
	HTTPAddr string

	MySQLDSN string

	RedisCoreAddr  string
	RedisCacheAddr string

	S3Endpoint   string
	S3AccessKey  string
	S3SecretKey  string
	S3Region     string
	S3PermBucket string
	S3TmpBucket  string

	QdrantURL string
	BleveRoot string

	// YtDLP is the yt-dlp binary used by the YouTube extractor.
	YtDLP string

	MQEndpoint  string
	MQAccessKey string
	MQSecretKey string

	// InProcessDispatch is an explicit single-process development escape hatch.
	// Without it an empty MQ endpoint is a startup error, so a deployment cannot
	// silently lose the broker's retry/DLQ/lease guarantees (§3.1.4, §6.3).
	InProcessDispatch bool

	AdminUsername string
	AdminPassword string

	SessionTTL time.Duration

	// Source is the config file that was loaded, or empty when only built-in
	// defaults and environment overrides were used.
	Source string
}

const defaultPath = "config.yaml"

// fileConfig mirrors the YAML schema. Pointer fields distinguish an omitted key
// from an explicit zero value so a config file can override only what it sets.
type fileConfig struct {
	HTTP     *fileHTTP     `yaml:"http"`
	MySQL    *fileMySQL    `yaml:"mysql"`
	Redis    *fileRedis    `yaml:"redis"`
	S3       *fileS3       `yaml:"s3"`
	Qdrant   *fileQdrant   `yaml:"qdrant"`
	Bleve    *fileBleve    `yaml:"bleve"`
	YtDLP    *string       `yaml:"ytdlp"`
	MQ       *fileMQ       `yaml:"mq"`
	Dispatch *fileDispatch `yaml:"dispatch"`
	Admin    *fileAdmin    `yaml:"admin"`
	Session  *fileSession  `yaml:"session"`
}

type fileHTTP struct {
	Addr *string `yaml:"addr"`
}

type fileMySQL struct {
	DSN *string `yaml:"dsn"`
}

type fileRedis struct {
	CoreAddr  *string `yaml:"core_addr"`
	CacheAddr *string `yaml:"cache_addr"`
}

type fileS3 struct {
	Endpoint   *string `yaml:"endpoint"`
	AccessKey  *string `yaml:"access_key"`
	SecretKey  *string `yaml:"secret_key"`
	Region     *string `yaml:"region"`
	PermBucket *string `yaml:"perm_bucket"`
	TmpBucket  *string `yaml:"tmp_bucket"`
}

type fileQdrant struct {
	URL *string `yaml:"url"`
}

type fileBleve struct {
	Root *string `yaml:"root"`
}

type fileMQ struct {
	Endpoint  *string `yaml:"endpoint"`
	AccessKey *string `yaml:"access_key"`
	SecretKey *string `yaml:"secret_key"`
}

type fileDispatch struct {
	InProcess *bool `yaml:"in_process"`
}

type fileAdmin struct {
	Username *string `yaml:"username"`
	Password *string `yaml:"password"`
}

type fileSession struct {
	TTL *string `yaml:"ttl"`
}

// Load reads bootstrap configuration in this order: built-in defaults, then the
// config file, then environment overrides. An explicitly selected file must
// exist; the default config.yaml is optional so existing env-only deployments
// keep working.
func Load() (Config, error) {
	cfg := defaults()

	path := os.Getenv("UPSEEK_CONFIG")
	explicit := path != ""
	if !explicit {
		path = defaultPath
	}
	if err := applyFile(&cfg, path, explicit); err != nil {
		return Config{}, err
	}
	if err := applyEnv(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func defaults() Config {
	return Config{
		HTTPAddr: ":8090",

		// The DATETIME columns hold UTC wall-clock, written by CURRENT_TIMESTAMP
		// and NOW, and the API renders that same value as UTC (loc=UTC). The
		// session time zone is pinned to +00:00 so this holds whatever the
		// server's system or global zone is: the app must not inherit the
		// database container's clock configuration.
		MySQLDSN: "root:upseek@tcp(127.0.0.1:3307)/upseek?parseTime=true&charset=utf8mb4&collation=utf8mb4_0900_ai_ci&loc=UTC&time_zone=%27%2B00%3A00%27",

		RedisCoreAddr:  "127.0.0.1:6380",
		RedisCacheAddr: "127.0.0.1:6381",

		S3Endpoint:   "http://127.0.0.1:8333",
		S3AccessKey:  "upseek",
		S3SecretKey:  "upseeksecret",
		S3Region:     "us-east-1",
		S3PermBucket: "upseek-perm",
		S3TmpBucket:  "upseek-tmp",

		QdrantURL: "http://127.0.0.1:6333",
		BleveRoot: "./data/bleve",

		YtDLP: "yt-dlp",

		AdminUsername: "admin",
		AdminPassword: "admin",

		SessionTTL: 7 * 24 * time.Hour,
	}
}

func applyFile(cfg *Config, path string, explicit bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if explicit {
				return fmt.Errorf("config file %q: %w", path, err)
			}
			return nil
		}
		return fmt.Errorf("config file %q: %w", path, err)
	}

	var f fileConfig
	if err := yaml.UnmarshalWithOptions(data, &f, yaml.DisallowUnknownField()); err != nil {
		return fmt.Errorf("config file %q: %w", path, err)
	}

	if f.HTTP != nil && f.HTTP.Addr != nil {
		cfg.HTTPAddr = *f.HTTP.Addr
	}
	if f.MySQL != nil && f.MySQL.DSN != nil {
		cfg.MySQLDSN = *f.MySQL.DSN
	}
	if f.Redis != nil {
		if f.Redis.CoreAddr != nil {
			cfg.RedisCoreAddr = *f.Redis.CoreAddr
		}
		if f.Redis.CacheAddr != nil {
			cfg.RedisCacheAddr = *f.Redis.CacheAddr
		}
	}
	if f.S3 != nil {
		if f.S3.Endpoint != nil {
			cfg.S3Endpoint = *f.S3.Endpoint
		}
		if f.S3.AccessKey != nil {
			cfg.S3AccessKey = *f.S3.AccessKey
		}
		if f.S3.SecretKey != nil {
			cfg.S3SecretKey = *f.S3.SecretKey
		}
		if f.S3.Region != nil {
			cfg.S3Region = *f.S3.Region
		}
		if f.S3.PermBucket != nil {
			cfg.S3PermBucket = *f.S3.PermBucket
		}
		if f.S3.TmpBucket != nil {
			cfg.S3TmpBucket = *f.S3.TmpBucket
		}
	}
	if f.Qdrant != nil && f.Qdrant.URL != nil {
		cfg.QdrantURL = *f.Qdrant.URL
	}
	if f.Bleve != nil && f.Bleve.Root != nil {
		cfg.BleveRoot = *f.Bleve.Root
	}
	if f.YtDLP != nil {
		cfg.YtDLP = *f.YtDLP
	}
	if f.MQ != nil {
		if f.MQ.Endpoint != nil {
			cfg.MQEndpoint = *f.MQ.Endpoint
		}
		if f.MQ.AccessKey != nil {
			cfg.MQAccessKey = *f.MQ.AccessKey
		}
		if f.MQ.SecretKey != nil {
			cfg.MQSecretKey = *f.MQ.SecretKey
		}
	}
	if f.Dispatch != nil && f.Dispatch.InProcess != nil {
		cfg.InProcessDispatch = *f.Dispatch.InProcess
	}
	if f.Admin != nil {
		if f.Admin.Username != nil {
			cfg.AdminUsername = *f.Admin.Username
		}
		if f.Admin.Password != nil {
			cfg.AdminPassword = *f.Admin.Password
		}
	}
	if f.Session != nil && f.Session.TTL != nil {
		ttl, err := parseDuration(*f.Session.TTL)
		if err != nil {
			return fmt.Errorf("config file %q: session.ttl: %w", path, err)
		}
		if ttl <= 0 {
			return fmt.Errorf("config file %q: session.ttl must be positive", path)
		}
		cfg.SessionTTL = ttl
	}

	cfg.Source = path
	return nil
}

func applyEnv(cfg *Config) error {
	cfg.HTTPAddr = envOr("UPSEEK_HTTP_ADDR", cfg.HTTPAddr)
	cfg.MySQLDSN = envOr("UPSEEK_MYSQL_DSN", cfg.MySQLDSN)
	cfg.RedisCoreAddr = envOr("UPSEEK_REDIS_CORE", cfg.RedisCoreAddr)
	cfg.RedisCacheAddr = envOr("UPSEEK_REDIS_CACHE", cfg.RedisCacheAddr)
	cfg.S3Endpoint = envOr("UPSEEK_S3_ENDPOINT", cfg.S3Endpoint)
	cfg.S3AccessKey = envOr("UPSEEK_S3_ACCESS_KEY", cfg.S3AccessKey)
	cfg.S3SecretKey = envOr("UPSEEK_S3_SECRET_KEY", cfg.S3SecretKey)
	cfg.S3Region = envOr("UPSEEK_S3_REGION", cfg.S3Region)
	cfg.S3PermBucket = envOr("UPSEEK_S3_PERM_BUCKET", cfg.S3PermBucket)
	cfg.S3TmpBucket = envOr("UPSEEK_S3_TMP_BUCKET", cfg.S3TmpBucket)
	cfg.QdrantURL = envOr("UPSEEK_QDRANT_URL", cfg.QdrantURL)
	cfg.BleveRoot = envOr("UPSEEK_BLEVE_ROOT", cfg.BleveRoot)
	cfg.YtDLP = envOr("UPSEEK_YTDLP", cfg.YtDLP)
	cfg.MQEndpoint = envOr("UPSEEK_MQ_ENDPOINT", cfg.MQEndpoint)
	cfg.MQAccessKey = envOr("UPSEEK_MQ_ACCESS_KEY", cfg.MQAccessKey)
	cfg.MQSecretKey = envOr("UPSEEK_MQ_SECRET_KEY", cfg.MQSecretKey)
	cfg.AdminUsername = envOr("UPSEEK_ADMIN_USER", cfg.AdminUsername)
	cfg.AdminPassword = envOr("UPSEEK_ADMIN_PASSWORD", cfg.AdminPassword)

	if v := os.Getenv("UPSEEK_INPROCESS_DISPATCH"); v != "" {
		b, err := parseBool(v)
		if err != nil {
			return fmt.Errorf("UPSEEK_INPROCESS_DISPATCH: %w", err)
		}
		cfg.InProcessDispatch = b
	}
	if v := os.Getenv("UPSEEK_SESSION_TTL"); v != "" {
		ttl, err := parseDuration(v)
		if err != nil {
			return fmt.Errorf("UPSEEK_SESSION_TTL: %w", err)
		}
		if ttl <= 0 {
			return fmt.Errorf("UPSEEK_SESSION_TTL must be positive")
		}
		cfg.SessionTTL = ttl
	}
	return nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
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
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("invalid duration %q", v)
}
