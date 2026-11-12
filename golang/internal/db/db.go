package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	mysql "github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"

	"upseek/internal/db/migrations"
)

// DB wraps *sql.DB; callers use the embedded handle directly. dsn is kept so
// migrations can open their own connection with the flags goose needs.
type DB struct {
	*sql.DB
	dsn string
}

func Open(dsn string) (*DB, error) {
	normalized, err := normalizeDSN(dsn)
	if err != nil {
		return nil, err
	}
	d, err := sql.Open("mysql", normalized)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(32)
	d.SetMaxIdleConns(16)
	d.SetConnMaxLifetime(time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.PingContext(ctx); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("mysql ping: %w", err)
	}
	return &DB{DB: d, dsn: normalized}, nil
}

// normalizeDSN pins parseTime=true, loc=UTC, and session time_zone='+00:00' so
// custom deployment DSNs cannot accidentally drift DATETIME columns onto a host
// or container clock zone (DESIGN_v2 §2.4).
func normalizeDSN(dsn string) (string, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("parse dsn: %w", err)
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	if cfg.Params == nil {
		cfg.Params = make(map[string]string, 1)
	}
	if _, ok := cfg.Params["time_zone"]; !ok {
		cfg.Params["time_zone"] = "'+00:00'"
	}
	return cfg.FormatDSN(), nil
}

// Migrate applies the embedded goose migrations. goose sends a whole migration
// file as one batch, so it needs multiStatements; the serving pool keeps the
// flag off and this dedicated connection carries it instead.
func (db *DB) Migrate(ctx context.Context) error {
	dsn, err := migrationDSN(db.dsn)
	if err != nil {
		return err
	}
	mig, err := sql.Open("mysql", dsn)
	if err != nil {
		return fmt.Errorf("migrate open: %w", err)
	}
	defer func() { _ = mig.Close() }()

	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("mysql"); err != nil {
		return fmt.Errorf("migrate dialect: %w", err)
	}
	if err := goose.UpContext(ctx, mig, "."); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	slog.Info("schema is up to date")
	return nil
}

func migrationDSN(dsn string) (string, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("parse dsn: %w", err)
	}
	cfg.MultiStatements = true
	return cfg.FormatDSN(), nil
}
