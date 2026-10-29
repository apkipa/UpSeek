package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/infer"
	"upseek/internal/providers"
	"upseek/internal/vector"
)

// VisualRequest is one 搜画面 query. §5.2 routes on the input shape: Image
// alone is image-to-frame, Text alone is text-to-frame, both fuse.
type VisualRequest struct {
	Text    string  `json:"text"`
	Image   string  `json:"image"`
	Filters Filters `json:"filters"`
	Page    int     `json:"page"`
	// MinScore optionally overrides search.visual.min_score for this query.
	// A pointer distinguishes "not supplied" (use configured default) from an
	// explicit 0, which disables the cutoff.
	MinScore *float64 `json:"min_score"`
}

type Interval struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

type VisualHit struct {
	RepSec    float64    `json:"rep_sec"`
	Intervals []Interval `json:"intervals"`
	Score     float64    `json:"score"`
	JumpURL   string     `json:"jump_url,omitempty"`
}

// visualGroup is the cached grouped form from §5.3; video metadata is attached
// only for the page being served.
type visualGroup struct {
	VideoItemID uint64      `json:"video_item_id"`
	Score       float64     `json:"score"`
	Hits        []VisualHit `json:"hits"`
}

type VisualVideo struct {
	VideoItemID uint64      `json:"video_item_id"`
	Title       string      `json:"title"`
	CreatorName string      `json:"creator_name"`
	Platform    string      `json:"platform"`
	CoverKey    string      `json:"cover_key"`
	SourceURL   string      `json:"source_url"`
	MediaVer    *uint64     `json:"media_ver"`
	Score       float64     `json:"score"`
	Hits        []VisualHit `json:"hits"`
}

type VisualResult struct {
	Items []VisualVideo `json:"items"`
	Total int           `json:"total"`
	Page  int           `json:"page"`
	Size  int           `json:"size"`
}

// VisualService runs frame retrieval against the active model space, resolved
// from ai.visual.config on every query (§2.3).
type VisualService struct {
	vectors  *vector.Client
	db       *db.DB
	cache    *redis.Client
	cfg      *db.SysConfig
	k        int
	inflight singleflight.Group
}

func NewVisualService(v *vector.Client, database *db.DB, cache *redis.Client, cfg *db.SysConfig, k int) *VisualService {
	if k <= 0 {
		k = 4000
	}
	return &VisualService{vectors: v, db: database, cache: cache, cfg: cfg, k: k}
}

// limit reads search.visual.k on each query so the knob is hot-configurable.
func (s *VisualService) limit(ctx context.Context) int {
	if s.cfg != nil {
		return s.cfg.Int(ctx, "search.visual.k", "k", s.k)
	}
	return s.k
}

// defaultVisualMinScore trims low-similarity frames before video grouping. A
// frame-level cutoff is intentional: a weak frame must not ride on a strong
// sibling's video score, and returned videos must have at least one kept frame.
const defaultVisualMinScore = 0.55

func (s *VisualService) minScore(ctx context.Context) float64 {
	v := defaultVisualMinScore
	if s.cfg != nil {
		v = s.cfg.Float(ctx, "search.visual.min_score", "min_score", defaultVisualMinScore)
	}
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// resolveVisualMinScore applies a per-request override on top of the configured
// default; out-of-range values are clamped so a malformed client cannot turn
// the filter into an unbounded or inverted range.
func resolveVisualMinScore(req *float64, fallback float64) float64 {
	if req != nil {
		fallback = *req
	}
	if fallback < 0 {
		return 0
	}
	if fallback > 1 {
		return 1
	}
	return fallback
}

// §5.2 query instructions. Whole images and cropped sub-images share one prompt
// by design; the table defines no second image branch.
const (
	textInstruction      = "Find the video frame that matches this description: "
	imageInstruction     = "Find the video frame that contains this cropped region."
	imageTextInstruction = "Find the video frame that contains this cropped region and matches this description: "
)

// Query encodes the query vector for whichever shape arrived, retrieves K
// points, keeps only current-generation points and serves one page of videos.
func (s *VisualService) Query(ctx context.Context, req VisualRequest) (VisualResult, error) {
	text := strings.TrimSpace(req.Text)
	if req.Page < 1 {
		req.Page = 1
	}

	var (
		imageBytes []byte
		imageURI   string
	)
	if strings.TrimSpace(req.Image) != "" {
		raw, err := decodeQueryImage(req.Image)
		if err != nil {
			return VisualResult{}, err
		}
		imageURI, err = prepareQueryImage(raw)
		if err != nil {
			return VisualResult{}, err
		}
		imageBytes = raw
	}
	if len(imageBytes) == 0 && text == "" {
		return VisualResult{Items: []VisualVideo{}, Page: req.Page, Size: VideosPerPage}, nil
	}

	visual, err := providers.LoadVisual(ctx, s.cfg)
	if err != nil {
		return VisualResult{}, err
	}

	digest := queryDigest(imageBytes, text)
	vec, err := s.cachedEmbedding(ctx, "upseek:emb:q:"+visual.Space+":"+digest, visual.Embedder, imageURI, text)
	if err != nil {
		return VisualResult{}, err
	}

	minScore := resolveVisualMinScore(req.MinScore, s.minScore(ctx))
	key := "upseek:search:visual:" + visual.Space + ":" + digest + ":" + visualFiltersDigest(req.Filters) + ":" + fmt.Sprintf("%.4f", minScore)
	groups, err := s.groups(ctx, key, visual.Space, vec, req.Filters, minScore)
	if err != nil {
		return VisualResult{}, err
	}

	start, end := pageBounds(len(groups), req.Page)
	items, err := s.attachMeta(ctx, groups[start:end])
	if err != nil {
		return VisualResult{}, err
	}
	return VisualResult{Items: items, Total: len(groups), Page: req.Page, Size: VideosPerPage}, nil
}

// groups returns the cached grouped list, computing it on a miss.
func (s *VisualService) groups(ctx context.Context, key, space string, vec []float32, f Filters, minScore float64) ([]visualGroup, error) {
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var groups []visualGroup
			if json.Unmarshal(raw, &groups) == nil {
				return groups, nil
			}
		}
	}

	var scoreThreshold *float64
	if minScore > 0 {
		scoreThreshold = &minScore
	}
	points, err := s.vectors.Query(ctx, "visual_frames_"+space, vec, buildVisualFilter(f), s.limit(ctx), scoreThreshold)
	if err != nil {
		return nil, err
	}
	if len(points) == 0 {
		return []visualGroup{}, nil
	}

	// The generation filter needs the current visual_ver of every candidate
	// video, so one batched MySQL read covers dedupe and filtering together.
	ids := make([]uint64, 0, len(points))
	seen := make(map[uint64]struct{}, len(points))
	for _, p := range points {
		vid := payloadUint(p.Payload, "video_item_id")
		if vid == 0 {
			continue
		}
		if _, ok := seen[vid]; !ok {
			seen[vid] = struct{}{}
			ids = append(ids, vid)
		}
	}
	rows, err := s.loadVideoRows(ctx, ids)
	if err != nil {
		return nil, err
	}

	byVideo := make(map[uint64]*visualGroup, len(ids))
	for _, p := range points {
		vid := payloadUint(p.Payload, "video_item_id")
		gen := payloadUint(p.Payload, "visual_ver")
		row, ok := rows[vid]
		if !ok || !row.visualVer.Valid || uint64(row.visualVer.Int64) != gen || gen == 0 {
			continue
		}
		if p.Score < minScore {
			continue
		}
		g, ok := byVideo[vid]
		if !ok {
			g = &visualGroup{VideoItemID: vid}
			byVideo[vid] = g
		}
		hit := VisualHit{
			RepSec:    payloadFloat(p.Payload, "rep_sec"),
			Intervals: payloadIntervals(p.Payload),
			Score:     p.Score,
		}
		g.Hits = append(g.Hits, hit)
		if hit.Score > g.Score {
			g.Score = hit.Score
		}
	}

	groups := make([]visualGroup, 0, len(byVideo))
	for _, g := range byVideo {
		sort.Slice(g.Hits, func(i, j int) bool { return g.Hits[i].Score > g.Hits[j].Score })
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Score != groups[j].Score {
			return groups[i].Score > groups[j].Score
		}
		return groups[i].VideoItemID > groups[j].VideoItemID
	})
	if len(groups) > maxVideos {
		groups = groups[:maxVideos]
	}

	if s.cache != nil {
		if raw, err := json.Marshal(groups); err == nil {
			_ = s.cache.Set(ctx, key, raw, searchCacheTTL).Err()
		}
	}
	return groups, nil
}

// attachMeta fills the page with video rows; videos deleted since the cached
// list was written simply drop out.
func (s *VisualService) attachMeta(ctx context.Context, groups []visualGroup) ([]VisualVideo, error) {
	if len(groups) == 0 {
		return []VisualVideo{}, nil
	}
	ids := make([]uint64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.VideoItemID)
	}
	rows, err := s.loadVideoRows(ctx, ids)
	if err != nil {
		return nil, err
	}
	items := make([]VisualVideo, 0, len(groups))
	for _, g := range groups {
		row, ok := rows[g.VideoItemID]
		if !ok {
			continue
		}
		hits := make([]VisualHit, len(g.Hits))
		copy(hits, g.Hits)
		for i := range hits {
			hits[i].JumpURL = extractor.RenderURL(row.platform, row.externalID, row.pageNo, row.sourceURL, int(hits[i].RepSec))
		}
		var mediaVer *uint64
		if row.mediaVer.Valid {
			ver := uint64(row.mediaVer.Int64)
			mediaVer = &ver
		}
		items = append(items, VisualVideo{
			VideoItemID: g.VideoItemID,
			Title:       row.title,
			CreatorName: row.creator,
			Platform:    row.platform,
			CoverKey:    row.coverKey,
			SourceURL:   row.sourceURL,
			MediaVer:    mediaVer,
			Score:       g.Score,
			Hits:        hits,
		})
	}
	return items, nil
}

// cachedEmbedding keeps the query vector for 24h and collapses concurrent
// identical queries; the instruction is part of the deployment contract, so
// changing it requires flushing upseek:emb:q:*.
func (s *VisualService) cachedEmbedding(ctx context.Context, key string, embedder infer.Embedder, image, text string) ([]float32, error) {
	dim := embedder.Dimension()
	if vec, ok := s.readEmbedding(ctx, key, dim); ok {
		return vec, nil
	}
	v, err, _ := s.inflight.Do(key, func() (any, error) {
		if vec, ok := s.readEmbedding(ctx, key, dim); ok {
			return vec, nil
		}
		var (
			vec []float32
			err error
		)
		switch {
		case image != "" && text != "":
			vec, err = embedder.EmbedImage(ctx, image, imageTextInstruction+text)
		case image != "":
			vec, err = embedder.EmbedImage(ctx, image, imageInstruction)
		default:
			vec, err = embedder.EmbedText(ctx, textInstruction+text)
		}
		if err != nil {
			return nil, err
		}
		if s.cache != nil {
			_ = s.cache.Set(ctx, key, encodeEmbedding(vec), 24*time.Hour).Err()
		}
		return vec, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]float32), nil
}

func (s *VisualService) readEmbedding(ctx context.Context, key string, dim int) ([]float32, bool) {
	if s.cache == nil {
		return nil, false
	}
	raw, err := s.cache.Get(ctx, key).Bytes()
	if err != nil {
		return nil, false
	}
	return decodeEmbedding(raw, dim)
}

// encodeEmbedding stores the query vector as Little-Endian float32[dim] (§6.3).
func encodeEmbedding(vec []float32) []byte {
	out := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(v))
	}
	return out
}

func decodeEmbedding(raw []byte, dim int) ([]float32, bool) {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil, false
	}
	if dim > 0 && len(raw) != dim*4 {
		return nil, false
	}
	vec := make([]float32, len(raw)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return vec, true
}

func visualFiltersDigest(f Filters) string {
	raw, _ := json.Marshal(f)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RemoveVideo drops every point of the video from every registered space. An
// error on one collection does not hide the others' results.
func (s *VisualService) RemoveVideo(ctx context.Context, videoID uint64) error {
	spaces := providers.VisualSpaces(ctx, s.cfg)
	var firstErr error
	for _, sp := range spaces {
		err := s.vectors.DeleteByFilter(ctx, "visual_frames_"+sp, vector.Filter{
			Must: []vector.Condition{vector.Eq("video_item_id", videoID)},
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func buildVisualFilter(f Filters) *vector.Filter {
	var must []vector.Condition
	if f.VideoItemID != nil {
		must = append(must, vector.Eq("video_item_id", *f.VideoItemID))
	}
	if f.CreatorID != nil {
		must = append(must, vector.Eq("creator_id", *f.CreatorID))
	}
	if f.Platform != "" {
		must = append(must, vector.Eq("platform", f.Platform))
	}
	if f.FromUnix != nil || f.ToUnix != nil {
		must = append(must, vector.Between("pub_ts", f.FromUnix, f.ToUnix))
	}
	if len(must) == 0 {
		return nil
	}
	return &vector.Filter{Must: must}
}

func (s *VisualService) loadVideoRows(ctx context.Context, ids []uint64) (map[uint64]videoRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT v.id, v.title, v.cover_key, c.name, c.platform, v.external_id, v.page_no, v.source_url, v.visual_ver, v.media_ver "+
			"FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id IN ("+placeholders+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uint64]videoRow, len(ids))
	for rows.Next() {
		var (
			r   videoRow
			vis sql.NullInt64
			med sql.NullInt64
		)
		if err := rows.Scan(&r.id, &r.title, &r.coverKey, &r.creator, &r.platform, &r.externalID, &r.pageNo, &r.sourceURL, &vis, &med); err != nil {
			return nil, err
		}
		r.visualVer = vis
		r.mediaVer = med
		out[r.id] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load video rows: %w", err)
	}
	return out, nil
}

func payloadUint(p map[string]any, key string) uint64 {
	if v, ok := p[key]; ok {
		if f, ok := v.(float64); ok {
			return uint64(f)
		}
	}
	return 0
}

func payloadFloat(p map[string]any, key string) float64 {
	if v, ok := p[key]; ok {
		if f, ok := v.(float64); ok {
			return f
		}
	}
	return 0
}

func payloadIntervals(p map[string]any) []Interval {
	raw, ok := p["intervals"].([]any)
	if !ok {
		return nil
	}
	out := make([]Interval, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, Interval{
			StartSec: payloadFloat(m, "start_sec"),
			EndSec:   payloadFloat(m, "end_sec"),
		})
	}
	return out
}
