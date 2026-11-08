package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"UPSEEK_CONFIG", "UPSEEK_HTTP_ADDR", "UPSEEK_MYSQL_DSN",
		"UPSEEK_REDIS_CORE", "UPSEEK_REDIS_CACHE",
		"UPSEEK_S3_ENDPOINT", "UPSEEK_S3_ACCESS_KEY", "UPSEEK_S3_SECRET_KEY",
		"UPSEEK_S3_REGION", "UPSEEK_S3_PERM_BUCKET", "UPSEEK_S3_TMP_BUCKET",
		"UPSEEK_QDRANT_URL", "UPSEEK_BLEVE_ROOT", "UPSEEK_YTDLP",
		"UPSEEK_MQ_ENDPOINT", "UPSEEK_MQ_ACCESS_KEY", "UPSEEK_MQ_SECRET_KEY",
		"UPSEEK_INPROCESS_DISPATCH", "UPSEEK_ADMIN_USER", "UPSEEK_ADMIN_PASSWORD",
		"UPSEEK_SESSION_TTL",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadDefaultsWithoutConfigFile(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Source != "" {
		t.Fatalf("Source = %q, want empty", cfg.Source)
	}
	if cfg.HTTPAddr != ":8090" || cfg.SessionTTL != 168*time.Hour {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.MQEndpoint != "" || cfg.InProcessDispatch {
		t.Fatalf("queue defaults changed: endpoint=%q inprocess=%v", cfg.MQEndpoint, cfg.InProcessDispatch)
	}
}

func TestLoadDefaultConfigPathAndEnvPrecedence(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	err := os.WriteFile("config.yaml", []byte(`
http:
  addr: ":9090"
mysql:
  dsn: "file-dsn"
mq:
  endpoint: "file:8081"
  access_key: "file-key"
dispatch:
  in_process: true
session:
  ttl: "1h"
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_MQ_ENDPOINT", "env:8081")
	t.Setenv("UPSEEK_INPROCESS_DISPATCH", "false")
	t.Setenv("UPSEEK_SESSION_TTL", "90m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Source != "config.yaml" {
		t.Fatalf("Source = %q", cfg.Source)
	}
	if cfg.HTTPAddr != ":9090" || cfg.MySQLDSN != "file-dsn" {
		t.Fatalf("file values not applied: %+v", cfg)
	}
	if cfg.MQEndpoint != "env:8081" || cfg.MQAccessKey != "file-key" {
		t.Fatalf("precedence wrong: endpoint=%q key=%q", cfg.MQEndpoint, cfg.MQAccessKey)
	}
	if cfg.InProcessDispatch {
		t.Fatal("UPSEEK_INPROCESS_DISPATCH=false did not override file true")
	}
	if cfg.SessionTTL != 90*time.Minute {
		t.Fatalf("SessionTTL = %v", cfg.SessionTTL)
	}
}

func TestLoadExplicitConfigMustExist(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("UPSEEK_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Fatalf("err = %v, want missing-file error", err)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("mq:\n  endpont: 127.0.0.1:8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_CONFIG", path)

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an unknown config field")
	}
}

func TestLoadRejectsInvalidDuration(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("session:\n  ttl: tomorrow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_CONFIG", path)

	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "session.ttl") {
		t.Fatalf("err = %v, want session.ttl error", err)
	}
}

func TestLoadRepositoryConfig(t *testing.T) {
	clearEnv(t)
	t.Setenv("UPSEEK_CONFIG", "../../config.yaml")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load repository config: %v", err)
	}
	if cfg.MQEndpoint != "127.0.0.1:8081" || cfg.InProcessDispatch {
		t.Fatalf("queue config: endpoint=%q inprocess=%v", cfg.MQEndpoint, cfg.InProcessDispatch)
	}
	if cfg.SessionTTL != 168*time.Hour {
		t.Fatalf("SessionTTL = %v", cfg.SessionTTL)
	}
}
