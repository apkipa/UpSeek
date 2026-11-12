package pipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"upseek/internal/orchestrator"
	"upseek/internal/search"
	"upseek/internal/subtitle"
	"upseek/internal/tasks"
)

// runIndex rebuilds both subtitle documents for this video from the immutable
// S3 sources. It runs after MEDIA/ASR settle and never touches the media track.
func (d *Dispatcher) runIndex(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	var (
		ccVer     sql.NullInt64
		asrVer    sql.NullInt64
		creatorID uint64
		pubTime   sql.NullTime
	)
	d.report(ctx, row, 10, "读取字幕版本")
	if err := d.db.QueryRowContext(ctx,
		"SELECT cc_ver, asr_ver, creator_id, pub_time FROM video_item WHERE id = ?", row.VideoItemID).
		Scan(&ccVer, &asrVer, &creatorID, &pubTime); err != nil {
		return orchestrator.Result{}, err
	}

	var platform string
	_ = d.db.QueryRowContext(ctx, "SELECT platform FROM creator WHERE id = ?", creatorID).Scan(&platform)

	meta := search.Meta{CreatorID: creatorID, Platform: platform}
	if pubTime.Valid {
		meta.PubTS = pubTime.Time.Unix()
	}

	var (
		docs         []search.Doc
		removeTracks []string
	)
	tracks := []struct {
		name string
		ver  sql.NullInt64
	}{
		{"cc", ccVer},
		{"asr", asrVer},
	}
	for i, tr := range tracks {
		d.report(ctx, row, 20+i*20, fmt.Sprintf("构建 %s 字幕索引", tr.name))
		if !tr.ver.Valid || tr.ver.Int64 <= 0 {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		key := fmt.Sprintf("content/%d/%s.%d.json", row.VideoItemID, tr.name, tr.ver.Int64)
		raw, err := d.blob.GetBytes(ctx, d.blob.Perm, key)
		if err != nil {
			return orchestrator.Result{}, fmt.Errorf("read %s: %w", key, err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return orchestrator.Result{}, fmt.Errorf("decode %s: %w", key, err)
		}
		doc := search.BuildDoc(row.VideoItemID, tr.name, segs)
		if doc.NormSeq == "" {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		docs = append(docs, doc)
		d.log(ctx, row, "info", fmt.Sprintf("%s 字幕索引：%d 段", tr.name, len(segs)))
	}
	if len(removeTracks) > 0 {
		d.log(ctx, row, "info", fmt.Sprintf("移除无字幕轨：%v", removeTracks))
	}
	d.report(ctx, row, 70, "写入 Bleve 索引")
	if err := search.BatchUpdate(d.index, row.VideoItemID, docs, removeTracks, meta); err != nil {
		return orchestrator.Result{}, err
	}
	d.report(ctx, row, 95, "字幕索引已更新")
	return orchestrator.Result{}, nil
}
