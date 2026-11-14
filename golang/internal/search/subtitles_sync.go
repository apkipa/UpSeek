package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/blevesearch/bleve/v2"
	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/subtitle"
)

// IndexSubtitles synchronizes one video's CC and ASR positional n-gram
// documents in Bleve from its CAS hashes, invalidates Redis SubtitleDoc caches,
// and stamps norm_version when at least one track has a settled verdict
// (DESIGN_v2 §3.2, §4.2.3).
func IndexSubtitles(
	ctx context.Context,
	idx bleve.Index,
	database *sql.DB,
	bl *blob.Client,
	cache *redis.Client,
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
		ccHash    []byte
		asrStatus string
		asrHash   []byte
	)
	err := database.QueryRowContext(ctx,
		`SELECT v.creator_id, COALESCE(c.platform, ''), COALESCE(UNIX_TIMESTAMP(v.pub_time), 0),
		        v.cc_status, v.cc_hash, v.asr_status, v.asr_hash
		   FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id
		  WHERE v.id = ?`,
		videoID,
	).Scan(&creatorID, &platform, &pubTS, &ccStatus, &ccHash, &asrStatus, &asrHash)
	if errors.Is(err, sql.ErrNoRows) {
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
		hash   []byte
	}{
		{"cc", ccStatus, ccHash},
		{"asr", asrStatus, asrHash},
	} {
		hexHash := cas.EncodeHex(tr.hash)
		if tr.status != "READY" || hexHash == "" {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		if bl == nil {
			continue
		}
		raw, err := bl.GetBytes(ctx, blob.CASKey(hexHash))
		if err != nil {
			return fmt.Errorf("IndexSubtitles read %s (%s): %w", tr.name, hexHash, err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return fmt.Errorf("IndexSubtitles decode %s (%s): %w", tr.name, hexHash, err)
		}
		doc := BuildDoc(videoID, tr.name, segs)
		doc.Hash = hexHash
		if doc.NormSeq == "" {
			removeTracks = append(removeTracks, tr.name)
			continue
		}
		docs = append(docs, doc)
	}

	meta := Meta{CreatorID: creatorID, Platform: platform, PubTS: pubTS}
	if err := BatchUpdate(idx, videoID, docs, removeTracks, meta); err != nil {
		return fmt.Errorf("IndexSubtitles bleve %d: %w", videoID, err)
	}

	if cache != nil {
		for _, track := range []string{"cc", "asr"} {
			_ = cache.Del(ctx, fmt.Sprintf("upseek:subdoc:%d:%s", videoID, track)).Err()
		}
	}

	if ccStatus == "READY" || asrStatus == "READY" || (ccStatus != "PENDING" && asrStatus != "PENDING") {
		if _, err := database.ExecContext(ctx,
			"UPDATE video_item SET norm_version = ? WHERE id = ?",
			normVersion, videoID,
		); err != nil {
			return fmt.Errorf("IndexSubtitles stamp %d: %w", videoID, err)
		}
	}
	return nil
}

// IndexVideoSubtitles synchronizes one video's subtitle index via Service.
func (s *Service) IndexVideoSubtitles(ctx context.Context, videoID uint64, normVersion int) error {
	return IndexSubtitles(ctx, s.idx, s.db.DB, s.blob, s.cache, videoID, normVersion)
}

// SyncSubtitles quietly repairs subtitle Bleve documents at Master startup when
// CurrentNormVersion advances or the local Bleve directory was wiped, without
// creating synthetic video_task rows (DESIGN_v2 §4.2.3).
func (s *Service) SyncSubtitles(ctx context.Context, normVersion int) (int, error) {
	tracksQuery := bleve.NewDisjunctionQuery(termQuery("track", "asr"), termQuery("track", "cc"))
	res, err := s.idx.SearchInContext(ctx, bleve.NewSearchRequestOptions(tracksQuery, 0, 0, false))
	if err != nil {
		return 0, err
	}
	forceAll := res.Total == 0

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
