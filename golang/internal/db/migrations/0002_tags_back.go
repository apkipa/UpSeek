package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationNoTxContext(upTagsBack, downTagsBack)
}

// upTagsBack folds the legacy video_tag dictionary back into video_item.tags_json.
// Databases that never saw the dictionary have neither the table nor a missing
// column, so every step checks its own precondition.
func upTagsBack(ctx context.Context, db *sql.DB) error {
	hasTable, err := hasObject(ctx, db,
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = DATABASE() AND table_name = 'video_tag'`)
	if err != nil {
		return err
	}
	if !hasTable {
		return nil
	}
	hasColumn, err := hasObject(ctx, db,
		`SELECT COUNT(*) FROM information_schema.columns
		 WHERE table_schema = DATABASE() AND table_name = 'video_item' AND column_name = 'tags_json'`)
	if err != nil {
		return err
	}
	if !hasColumn {
		if _, err := db.ExecContext(ctx,
			`ALTER TABLE video_item ADD COLUMN tags_json JSON NULL COMMENT '视频标签数组' AFTER description`); err != nil {
			return fmt.Errorf("tags_back add column: %w", err)
		}
	}
	// Copy before dropping: the DROP is not reversible. Tag order is not
	// restored; JSON_ARRAYAGG does not preserve it either.
	if _, err := db.ExecContext(ctx,
		`UPDATE video_item v JOIN (
			SELECT video_item_id, JSON_ARRAYAGG(tag_raw) AS tags FROM video_tag GROUP BY video_item_id
		) t ON t.video_item_id = v.id SET v.tags_json = t.tags`); err != nil {
		return fmt.Errorf("tags_back copy: %w", err)
	}
	if _, err := db.ExecContext(ctx, "DROP TABLE video_tag"); err != nil {
		return fmt.Errorf("tags_back drop table: %w", err)
	}
	return nil
}

// downTagsBack cannot rebuild the dictionary: the source column is gone. The
// schema it would recreate is the one this migration removed.
func downTagsBack(context.Context, *sql.DB) error { return nil }

func hasObject(ctx context.Context, db *sql.DB, query string) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, query).Scan(&n); err != nil {
		return false, fmt.Errorf("tags_back probe: %w", err)
	}
	return n > 0, nil
}
