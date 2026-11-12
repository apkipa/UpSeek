package search

import (
	"context"
	"fmt"
	"strings"

	"upseek/internal/db"
)

// loadVideoRows batches the candidate videos behind a search result. The subtitle
// path needs the CC/ASR generations and the visual path needs the visual one, so
// one query selects the superset: two extra integers are cheaper than keeping two
// copies of this function in sync.
// Filters are applied in SQL only when the caller has them.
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

	sqlText := "SELECT v.id, v.title, v.cover_key, c.name, c.platform, v.external_id, v.page_no, " +
		"v.source_url, v.cc_ver, v.asr_ver, v.visual_ver, v.media_ver" +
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
		var v videoRow
		if err := rows.Scan(&v.id, &v.title, &v.coverKey, &v.creator, &v.platform, &v.externalID,
			&v.pageNo, &v.sourceURL, &v.ccVer, &v.asrVer, &v.visualVer, &v.mediaVer); err != nil {
			return nil, fmt.Errorf("scan video row: %w", err)
		}
		out[v.id] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load video rows: %w", err)
	}
	return out, nil
}

func attachVideoMeta[G, V any](ctx context.Context, database *db.DB, groups []G, idOf func(G) uint64, build func(G, videoRow, *uint64) V) ([]V, error) {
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
		var mediaVer *uint64
		if row.mediaVer.Valid {
			ver := uint64(row.mediaVer.Int64)
			mediaVer = &ver
		}
		items = append(items, build(g, row, mediaVer))
	}
	return items, nil
}
