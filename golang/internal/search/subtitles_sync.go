package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/subtitle"
)

// IndexSubtitles synchronizes one video's CC and ASR n-gram documents in
// Elasticsearch from its immutable S3 subtitle keys, stamps norm_version when
// at least one track has a settled verdict, and runs a post-write MySQL
// existence check to prevent concurrent delete resurrection (DESIGN_v2 §3.2, §6.2).
func IndexSubtitles(
	ctx context.Context,
	idx IndexStore,
	database *sql.DB,
	bl *blob.Client,
	_ *redis.Client,
	videoID uint64,
	normVersion int,
) error {
	if idx == nil || database == nil {
		return nil
	}
	var (
		creatorID uint64
		platform  string
		pubTS     int64
		ccStatus  string
		ccKey     string
		asrStatus string
		asrKey    string
	)
	err := database.QueryRowContext(ctx,
		`SELECT v.creator_id, COALESCE(c.platform, ''), COALESCE(UNIX_TIMESTAMP(v.pub_time), 0),
		        v.cc_status, v.cc_key, v.asr_status, v.asr_key
		   FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id
		  WHERE v.id = ?`,
		videoID,
	).Scan(&creatorID, &platform, &pubTS, &ccStatus, &ccKey, &asrStatus, &asrKey)
	if errors.Is(err, sql.ErrNoRows) {
		_ = idx.DeleteSubtitleDocs(ctx, videoID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("IndexSubtitles load %d: %w", videoID, err)
	}

	var (
		docs         []Doc
		removeTracks []string
	)
	for _, tr := range []struct {
		name   string
		status string
		key    string
	}{
		{"cc", ccStatus, ccKey},
		{"asr", asrStatus, asrKey},
	} {
		if tr.status != "READY" || tr.key == "" {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		if bl == nil {
			continue
		}
		raw, err := bl.GetBytes(ctx, tr.key)
		if err != nil {
			return fmt.Errorf("IndexSubtitles read %s (%s): %w", tr.name, tr.key, err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return fmt.Errorf("IndexSubtitles decode %s (%s): %w", tr.name, tr.key, err)
		}
		doc := BuildDoc(videoID, tr.name, segs)
		doc.Key = tr.key
		if doc.NormSeq == "" {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		docs = append(docs, doc)
	}

	meta := Meta{CreatorID: creatorID, Platform: platform, PubTS: pubTS}
	if err := idx.BatchUpdateSubtitles(ctx, videoID, docs, removeTracks, meta); err != nil {
		return fmt.Errorf("IndexSubtitles es %d: %w", videoID, err)
	}

	if ccStatus == "READY" || asrStatus == "READY" || (ccStatus != "PENDING" && asrStatus != "PENDING") {
		if _, err := database.ExecContext(ctx,
			"UPDATE video_item SET norm_version = ? WHERE id = ?",
			normVersion, videoID,
		); err != nil {
			return fmt.Errorf("IndexSubtitles stamp %d: %w", videoID, err)
		}
	}

	// Guard against concurrent delete resurrection (DESIGN_v2 §6.2).
	if !videoExists(ctx, database, videoID) {
		_ = idx.DeleteVideo(ctx, videoID)
	}
	return nil
}

// IndexVideoSubtitles synchronizes one video's subtitle index via Service.
func (s *Service) IndexVideoSubtitles(ctx context.Context, videoID uint64, normVersion int) error {
	return IndexSubtitles(ctx, s.idx, s.db.DB, s.blob, s.cache, videoID, normVersion)
}

// SyncSubtitles quietly repairs subtitle Elasticsearch documents at Master
// startup when CurrentNormVersion advances or the ES index is empty, without
// creating synthetic video_task rows (DESIGN_v2 §4.2.3).
func (s *Service) SyncSubtitles(ctx context.Context, normVersion int) (int, error) {
	if s.idx == nil {
		return 0, nil
	}
	count, err := s.idx.SubtitleCount(ctx)
	if err != nil {
		return 0, err
	}
	forceAll := count == 0

	sqlText := "SELECT id FROM video_item WHERE (cc_status != 'PENDING' OR asr_status != 'PENDING')"
	var args []any
	if !forceAll {
		sqlText += " AND norm_version != ?"
		args = append(args, normVersion)
	}
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return 0, err
	}
	var ids []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	rebuilt := 0
	for _, id := range ids {
		if err := s.IndexVideoSubtitles(ctx, id, normVersion); err != nil {
			return rebuilt, err
		}
		rebuilt++
	}
	return rebuilt, nil
}
