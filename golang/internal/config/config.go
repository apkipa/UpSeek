package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds process-level wiring. Runtime knobs live in sys_config instead;
// everything here is bootstrap-only and comes from the environment.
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
}

func Load() Config {
	return Config{
		HTTPAddr: sysenv("UPSEEK_HTTP_ADDR", ":8090"),

		MySQLDSN: sysenv("UPSEEK_MYSQL_DSN",
			"root:upseek@tcp(127.0.0.1:3307)/upseek?parseTime=true&charset=utf8mb4&collation=utf8mb4_0900_ai_ci&loc=Local"),

		RedisCoreAddr:  sysenv("UPSEEK_REDIS_CORE", "127.0.0.1:6380"),
		RedisCacheAddr: sysenv("UPSEEK_REDIS_CACHE", "127.0.0.1:6381"),

		S3Endpoint:   sysenv("UPSEEK_S3_ENDPOINT", "http://127.0.0.1:8333"),
		S3AccessKey:  sysenv("UPSEEK_S3_ACCESS_KEY", "upseek"),
		S3SecretKey:  sysenv("UPSEEK_S3_SECRET_KEY", "upseeksecret"),
		S3Region:     sysenv("UPSEEK_S3_REGION", "us-east-1"),
		S3PermBucket: sysenv("UPSEEK_S3_PERM_BUCKET", "upseek-perm"),
		S3TmpBucket:  sysenv("UPSEEK_S3_TMP_BUCKET", "upseek-tmp"),

		QdrantURL: sysenv("UPSEEK_QDRANT_URL", "http://127.0.0.1:6333"),
		BleveRoot: sysenv("UPSEEK_BLEVE_ROOT", "./data/bleve"),

		YtDLP: sysenv("UPSEEK_YTDLP", "yt-dlp"),

		MQEndpoint:        sysenv("UPSEEK_MQ_ENDPOINT", ""),
		MQAccessKey:       sysenv("UPSEEK_MQ_ACCESS_KEY", ""),
		MQSecretKey:       sysenv("UPSEEK_MQ_SECRET_KEY", ""),
		InProcessDispatch: boolEnv("UPSEEK_INPROCESS_DISPATCH"),

		AdminUsername: sysenv("UPSEEK_ADMIN_USER", "admin"),
		AdminPassword: sysenv("UPSEEK_ADMIN_PASSWORD", "admin"),

		SessionTTL: durationEnv("UPSEEK_SESSION_TTL", 7*24*time.Hour),
	}
}

func sysenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func boolEnv(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func durationEnv(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	return def
}
