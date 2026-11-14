package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(k, "UPSEEK_") {
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		for _, entry := range os.Environ() {
			k, _, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(k, "UPSEEK_") {
				_ = os.Unsetenv(k)
			}
		}
	})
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
	if cfg.AdminUsername != "admin" || cfg.AdminPassword != "" {
		t.Fatalf("admin defaults = (%q, %q), want (admin, empty)", cfg.AdminUsername, cfg.AdminPassword)
	}
	if cfg.LogLevel != "info" || cfg.LogFormat != "json" {
		t.Fatalf("log defaults = (%q, %q)", cfg.LogLevel, cfg.LogFormat)
	}
	if cfg.Role != "all" || cfg.S3Bucket != "upseek" {
		t.Fatalf("role/bucket defaults = (%q, %q), want (all, upseek)", cfg.Role, cfg.S3Bucket)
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
  cookie_secure: true
mysql:
  dsn: "file-dsn"
redis:
  core_addr: "redis://:secret@127.0.0.1:6380/0"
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
	t.Setenv("UPSEEK_DISPATCH_IN_PROCESS", "false")
	t.Setenv("UPSEEK_SESSION_TTL", "90m")
	t.Setenv("UPSEEK_HTTP_TRUSTED_PROXIES", "127.0.0.1, 10.0.0.0/8")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Source != "config.yaml" {
		t.Fatalf("Source = %q", cfg.Source)
	}
	if cfg.HTTPAddr != ":9090" || !cfg.HTTPCookieSecure || cfg.MySQLDSN != "file-dsn" {
		t.Fatalf("file values not applied: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.HTTPTrustedProxies, []string{"127.0.0.1", "10.0.0.0/8"}) {
		t.Fatalf("HTTPTrustedProxies = %#v", cfg.HTTPTrustedProxies)
	}
	if cfg.RedisCoreAddr != "redis://:secret@127.0.0.1:6380/0" {
		t.Fatalf("RedisCoreAddr = %q", cfg.RedisCoreAddr)
	}
	if cfg.MQEndpoint != "env:8081" || cfg.MQAccessKey != "file-key" {
		t.Fatalf("precedence wrong: endpoint=%q key=%q", cfg.MQEndpoint, cfg.MQAccessKey)
	}
	if cfg.InProcessDispatch {
		t.Fatal("UPSEEK_DISPATCH_IN_PROCESS=false did not override file true")
	}
	if cfg.SessionTTL != 90*time.Minute {
		t.Fatalf("SessionTTL = %v", cfg.SessionTTL)
	}
}

func TestEnvExplicitEmptyOverridesFileValue(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("mq:\n  endpoint: 127.0.0.1:8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_CONFIG", path)
	t.Setenv("UPSEEK_MQ_ENDPOINT", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQEndpoint != "" {
		t.Fatalf("MQEndpoint = %q, want empty override", cfg.MQEndpoint)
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

	// Unknown field under a known UPSEEK_<SECTION>_* prefix must also fail.
	if err := os.WriteFile(path, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_MQ_ENDPONT", "127.0.0.1:8081")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an unknown UPSEEK_MQ_* env field")
	}
}

func TestLoadRejectsInvalidDurationAndShortAdminPassword(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("session:\n  ttl: tomorrow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_CONFIG", path)
	if _, err := Load(); err == nil {
		t.Fatal("accepted invalid session.ttl")
	}

	// Explicit empty session.ttl must fail instead of silently falling back.
	if err := os.WriteFile(path, []byte("session:\n  ttl: \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("accepted empty session.ttl")
	}

	if err := os.WriteFile(path, []byte("admin:\n  password: short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "admin.password") {
		t.Fatalf("err = %v, want short admin.password error", err)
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
	if cfg.AdminPassword != "admin1234" || cfg.LogFormat != "text" {
		t.Fatalf("repo dev config mismatch: adminPass=%q logFormat=%q", cfg.AdminPassword, cfg.LogFormat)
	}
	if cfg.SessionTTL != 168*time.Hour {
		t.Fatalf("SessionTTL = %v", cfg.SessionTTL)
	}
	if cfg.Role != "all" || cfg.S3Bucket != "upseek" {
		t.Fatalf("repo role/bucket = (%q, %q)", cfg.Role, cfg.S3Bucket)
	}
}

func TestLoadRoleValidation(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())

	t.Setenv("UPSEEK_ROLE", "worker")
	t.Setenv("UPSEEK_S3_BUCKET", "custom-bucket")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load worker role: %v", err)
	}
	if cfg.Role != "worker" || cfg.S3Bucket != "custom-bucket" {
		t.Fatalf("got role=%q bucket=%q", cfg.Role, cfg.S3Bucket)
	}

	t.Setenv("UPSEEK_DISPATCH_IN_PROCESS", "true")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "role=worker") {
		t.Fatalf("err = %v, want worker+in_process rejection", err)
	}

	t.Setenv("UPSEEK_DISPATCH_IN_PROCESS", "false")
	t.Setenv("UPSEEK_ROLE", "bogus")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "role:") {
		t.Fatalf("err = %v, want invalid role error", err)
	}
}

func TestLoadCommentOnlyAndExplicitZeroValues(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()

	for _, content := range []string{
		"# only comments\n\n",
		"--- # document header with inline comment\n...\n",
		"s3:\n  # access_key: upseek\n",
	} {
		commentOnly := filepath.Join(dir, "comments.yaml")
		if err := os.WriteFile(commentOnly, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("UPSEEK_CONFIG", commentOnly)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load comment-only (%q): %v", content, err)
		}
		if cfg.Source != commentOnly || cfg.HTTPAddr != ":8090" || cfg.S3AccessKey != "upseek" {
			t.Fatalf("comment-only zeroed defaults: %+v", cfg)
		}
	}

	explicitZero := filepath.Join(dir, "zero.yaml")
	if err := os.WriteFile(explicitZero, []byte("s3:\n  secret_key: \"\"\ndispatch:\n  in_process: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSEEK_CONFIG", explicitZero)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load explicit zero: %v", err)
	}
	if cfg.S3SecretKey != "" || cfg.S3AccessKey != "upseek" || cfg.InProcessDispatch {
		t.Fatalf("explicit zero or sibling default broken: %+v", cfg)
	}
}
