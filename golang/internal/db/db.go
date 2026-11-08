package db

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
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

// migrateTags upgrades databases that predate video_tag. Each step checks its
// own precondition; ordering only has to satisfy data dependencies, since tags
// must move before the source column is dropped.
func (db *DB) migrateTags(ctx context.Context) error {
	if err := db.normalizeTagCollation(ctx); err != nil {
		return err
	}
	if err := db.dropLegacyTagIndex(ctx); err != nil {
		return err
	}
	return db.moveTagsIntoDictionary(ctx)
}

// normalizeTagCollation moves tag_norm from the table's _ai_ci default to
// utf8mb4_0900_bin. The column already holds a value folded by InsertVideoTags;
// _ai_ci would fold accents and ß a second time and merge tags the writer keeps
// apart.
func (db *DB) normalizeTagCollation(ctx context.Context) error {
	const want = "utf8mb4_0900_bin"
	var collation string
	err := db.QueryRowContext(ctx,
		`SELECT collation_name FROM information_schema.columns
		 WHERE table_schema = DATABASE() AND table_name = 'video_tag' AND column_name = 'tag_norm'`).Scan(&collation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrate video_tag collation: %w", err)
	}
	if collation == want {
		return nil
	}
	if _, err := db.ExecContext(ctx,
		`ALTER TABLE video_tag MODIFY tag_norm VARCHAR(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin NOT NULL
		 COMMENT '小写规范形，二进制比较'`); err != nil {
		return fmt.Errorf("migrate video_tag collation: %w", err)
	}
	return nil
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

// moveTagsIntoDictionary copies video_item.tags_json into video_tag and drops
// the column, leaving the dictionary as the only place a tag lives. It runs once
// per database: with the column gone the guard makes it a no-op.
func (db *DB) moveTagsIntoDictionary(ctx context.Context) error {
	var legacy int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.columns
		 WHERE table_schema = DATABASE() AND table_name = 'video_item' AND column_name = 'tags_json'`).Scan(&legacy); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	if legacy == 0 {
		return nil
	}

	type taggedItem struct {
		id   uint64
		tags []string
	}
	rows, err := db.QueryContext(ctx, `SELECT id, tags_json FROM video_item WHERE tags_json IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	var items []taggedItem
	for rows.Next() {
		var (
			id  uint64
			raw []byte
			tag []string
		)
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return fmt.Errorf("migrate tags: %w", err)
		}
		// A non-array value never carried usable tags.
		if json.Unmarshal(raw, &tag) != nil {
			continue
		}
		items = append(items, taggedItem{id: id, tags: tag})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}

	// Copy before dropping: the ALTER is not reversible and an interrupted copy
	// would lose the tags outright.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	for _, it := range items {
		if err := InsertVideoTags(ctx, tx, it.id, it.tags); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migrate tags: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate tags: %w", err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE video_item DROP COLUMN tags_json`); err != nil {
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
