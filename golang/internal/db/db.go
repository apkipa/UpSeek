package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

//go:embed schema.sql
var schemaSQL string

// DB wraps *sql.DB; callers use the embedded handle directly.
type DB struct{ *sql.DB }

func Open(dsn string) (*DB, error) {
	d, err := sql.Open("mysql", dsn)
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
	return &DB{d}, nil
}

// Migrate applies schema.sql. Every statement is CREATE TABLE IF NOT EXISTS, so
// it is safe to run on each start; the steps after it converge databases created
// by an older schema and become no-ops once they have run.
func (db *DB) Migrate(ctx context.Context) error {
	for _, stmt := range splitSQL(schemaSQL) {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate statement: %w", err)
		}
	}
	return db.migrateTags(ctx)
}

// migrateTags converges databases that predate the current tag layout. Each
// step checks its own precondition, so both a fresh database and one that went
// through the video_tag detour are handled.
func (db *DB) migrateTags(ctx context.Context) error {
	if err := db.dropLegacyTagIndex(ctx); err != nil {
		return fmt.Errorf("migrateTags: %w", err)
	}
	return db.restoreTagJSON(ctx)
}

func (db *DB) dropLegacyTagIndex(ctx context.Context) error {
	var existing int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.statistics
		 WHERE table_schema = DATABASE() AND table_name = 'video_item' AND index_name = 'idx_tags'`).Scan(&existing); err != nil {
		return fmt.Errorf("migrate drop idx_tags: %w", err)
	}
	if existing == 0 {
		return nil
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE video_item DROP INDEX idx_tags"); err != nil {
		return fmt.Errorf("migrate drop idx_tags: %w", err)
	}
	return nil
}

// restoreTagJSON folds every video_tag row back into video_item.tags_json and
// drops the table. Tag order is not restored: order carries no meaning here and
// JSON_ARRAYAGG does not preserve it anyway.
func (db *DB) restoreTagJSON(ctx context.Context) error {
	var hasTable int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = DATABASE() AND table_name = 'video_tag'`).Scan(&hasTable); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	if hasTable == 0 {
		return nil
	}
	var hasColumn int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.columns
		 WHERE table_schema = DATABASE() AND table_name = 'video_item' AND column_name = 'tags_json'`).Scan(&hasColumn); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	if hasColumn == 0 {
		if _, err := db.ExecContext(ctx,
			`ALTER TABLE video_item ADD COLUMN tags_json JSON NULL COMMENT '视频标签数组' AFTER description`); err != nil {
			return fmt.Errorf("migrate tags: %w", err)
		}
	}
	// Copy before dropping: the DROP is not reversible.
	if _, err := db.ExecContext(ctx,
		`UPDATE video_item v JOIN (
			SELECT video_item_id, JSON_ARRAYAGG(tag_raw) AS tags FROM video_tag GROUP BY video_item_id
		) t ON t.video_item_id = v.id SET v.tags_json = t.tags`); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE video_tag`); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	return nil
}

func splitSQL(src string) []string {
	parts := strings.Split(src, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
