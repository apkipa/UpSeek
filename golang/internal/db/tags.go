package db

import (
	"context"
	"database/sql"
	"strings"
)

// InsertVideoTags writes one video_tag row per distinct tag. Trimming and the
// case fold live here so every writer — the ingest paths and the one-time
// migration — agrees on what counts as the same tag.
func InsertVideoTags(ctx context.Context, tx *sql.Tx, videoID uint64, tags []string) error {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	args := make([]any, 0, len(tags)*3)
	for _, tag := range tags {
		raw := strings.TrimSpace(tag)
		if raw == "" {
			continue
		}
		norm := strings.ToLower(raw)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		args = append(args, videoID, raw, norm)
	}
	if len(args) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("(?, ?, ?),", len(args)/3), ",")
	_, err := tx.ExecContext(ctx,
		"INSERT IGNORE INTO video_tag (video_item_id, tag_raw, tag_norm) VALUES "+placeholders, args...)
	return err
}

// DeleteVideoTags removes the dictionary rows of one item, paired with
// InsertVideoTags so both directions of the table live in this file.
func DeleteVideoTags(ctx context.Context, tx *sql.Tx, videoID uint64) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM video_tag WHERE video_item_id = ?", videoID)
	return err
}
