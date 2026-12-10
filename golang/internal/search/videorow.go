package search

import (
	"context"
	"fmt"
	"strings"

	"upseek/internal/db"
)

// loadVideoRows batches the candidate videos behind a search result. Filters
// are applied in SQL only when the caller supplies them.
func loadVideoRows(ctx context.Context, database *db.DB, ids []uint64, f *Filters) (map[uint64]videoRow, error) {
	out := make(map[uint64]videoRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+4)
	for _, id := range ids {
		args = append(args, id)
	}

	sqlText := "SELECT v.id, v.creator_id, v.title, v.part_title, v.ingest_mode, v.cover_key, " +
		"COALESCE(c.name, ''), COALESCE(c.platform, 'other'), v.duration_sec, " +
		"DATE_FORMAT(v.pub_time, '%Y-%m-%dT%H:%i:%sZ'), v.source_url, " +
		"v.cc_status, v.cc_key, v.asr_status, v.asr_key, v.sprite_key, v.media_status" +
		db.VideoJoin + " WHERE v.id IN (" + placeholders + ")"
	if f != nil {
		if f.CreatorID != nil {
			sqlText += " AND v.creator_id = ?"
			args = append(args, *f.CreatorID)
		}
		if f.Platform != "" {
			sqlText += " AND c.platform = ?"
			args = append(args, f.Platform)
		}
		if f.FromUnix != nil {
			sqlText += " AND v.pub_time >= FROM_UNIXTIME(?)"
			args = append(args, *f.FromUnix)
		}
		if f.ToUnix != nil {
			sqlText += " AND v.pub_time <= FROM_UNIXTIME(?)"
			args = append(args, *f.ToUnix)
		}
	}

	rows, err := database.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("load video rows: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			v       videoRow
			pubTime *string
		)
		if err := rows.Scan(&v.id, &v.creatorID, &v.title, &v.partTitle, &v.ingestMode, &v.coverKey,
			&v.creator, &v.platform, &v.durationSec, &pubTime, &v.sourceURL,
			&v.ccStatus, &v.ccKey, &v.asrStatus, &v.asrKey, &v.spriteKey, &v.mediaStatus); err != nil {
			return nil, fmt.Errorf("scan video row: %w", err)
		}
		if pubTime != nil && *pubTime != "" {
			v.pubTime = pubTime
		}
		out[v.id] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load video rows: %w", err)
	}
	return out, nil
}

func attachVideoMeta[G, V any](ctx context.Context, database *db.DB, groups []G, idOf func(G) uint64, build func(G, videoRow) V) ([]V, error) {
	if len(groups) == 0 {
		return []V{}, nil
	}
	ids := make([]uint64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, idOf(g))
	}
	rows, err := loadVideoRows(ctx, database, ids, nil)
	if err != nil {
		return nil, err
	}
	items := make([]V, 0, len(groups))
	for _, g := range groups {
		row, ok := rows[idOf(g)]
		if !ok {
			continue
		}
		items = append(items, build(g, row))
	}
	return items, nil
}
