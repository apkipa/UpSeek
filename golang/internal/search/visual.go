package search

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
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

// VisualFramePayload is what pipeline/visual_worker.go writes for every point in
// visual_frames_<space>, and the only shape the searcher accepts. Both sides use
// this type, so a renamed or retyped field is a compile error or an unmarshal
// error instead of a silent zero that empties a result page.
type VisualFramePayload struct {
	VideoItemID uint64     `json:"video_item_id"`
	VisualVer   uint64     `json:"visual_ver"`
	CreatorID   uint64     `json:"creator_id"`
	Platform    string     `json:"platform"`
	PubTS       int64      `json:"pub_ts"`
	FrameCount  int        `json:"frame_count"`
	RepSec      float64    `json:"rep_sec"`
	Intervals   []Interval `json:"intervals"`
}

type VisualHit struct {
	RepSec    float64    `json:"rep_sec"`
	Intervals []Interval `json:"intervals"`
	Score     float64    `json:"score"`
	JumpURL   string     `json:"jump_url,omitempty"`
}

// logSkipped reports payloads the decoder rejected. Without it a schema drift that
// affects every point would surface only as "no results".
func logSkipped(malformed, total int, space string) {
	if malformed > 0 {
		slog.Warn("visual search: skipped malformed points", "malformed", malformed, "total", total, "space", space)
	}
}

// visualCandidate is one decoded Qdrant point: the score from the vector query and
// its payload as a typed value.
type visualCandidate struct {
	score   float64
	payload VisualFramePayload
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
		k = DefaultVisualK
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

// DefaultVisualK is the unconfigured search.visual.k candidate count. The
// management API reports it as the key's default.
const DefaultVisualK = 4000

// DefaultVisualMinScore trims low-similarity frames before video grouping. A
// frame-level cutoff is intentional: a weak frame must not ride on a strong
// sibling's video score, and returned videos must have at least one kept frame.
const DefaultVisualMinScore = 0.55

func (s *VisualService) minScore(ctx context.Context) float64 {
	v := DefaultVisualMinScore
	if s.cfg != nil {
		v = s.cfg.Float(ctx, "search.visual.min_score", "min_score", DefaultVisualMinScore)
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

// instructionVersion fingerprints the three prompts above and is part of every
// query cache key: editing a prompt starts a new key space instead of serving
// vectors encoded with the old instruction.
var instructionVersion = func() string {
	sum := sha256.Sum256([]byte(textInstruction + "\n" + imageInstruction + "\n" + imageTextInstruction))
	return hex.EncodeToString(sum[:4])
}()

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
	vec, err := s.cachedEmbedding(ctx, "upseek:emb:q:"+instructionVersion+":"+visual.Space+":"+digest, visual.Embedder, imageURI, text)
	if err != nil {
		return VisualResult{}, err
	}

	minScore := resolveVisualMinScore(req.MinScore, s.minScore(ctx))
	key := "upseek:search:visual:" + instructionVersion + ":" + visual.Space + ":" + digest + ":" + visualFiltersDigest(req.Filters) + ":" + fmt.Sprintf("%.4f", minScore)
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

	// Decode once, up front: both passes below then work on typed values, and a
	// payload that does not fit VisualFramePayload is reported as schema drift
	// instead of being read as a field of zeros.
	candidates := make([]visualCandidate, 0, len(points))
	malformed := 0
	for _, p := range points {
		var pl VisualFramePayload
		if err := json.Unmarshal(p.Payload, &pl); err != nil || pl.VideoItemID == 0 {
			malformed++
			continue
		}
		candidates = append(candidates, visualCandidate{score: p.Score, payload: pl})
	}
	if len(candidates) == 0 {
		// Report before returning: a payload the decoder rejects on every point
		// is exactly the case that must not look like an empty result set.
		logSkipped(malformed, len(points), space)
		return []visualGroup{}, nil
	}

	// The generation filter needs the current visual_ver of every candidate
	// video, so one batched MySQL read covers dedupe and filtering together.
	ids := make([]uint64, 0, len(candidates))
	seen := make(map[uint64]struct{}, len(candidates))
	for _, c := range candidates {
		vid := c.payload.VideoItemID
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
	for _, c := range candidates {
		vid, gen := c.payload.VideoItemID, c.payload.VisualVer
		row, ok := rows[vid]
		if !ok || !row.visualVer.Valid || uint64(row.visualVer.Int64) != gen || gen == 0 {
			continue
		}
		if c.score < minScore {
			continue
		}
		g, ok := byVideo[vid]
		if !ok {
			g = &visualGroup{VideoItemID: vid}
			byVideo[vid] = g
		}
		hit := VisualHit{
			RepSec:    c.payload.RepSec,
			Intervals: c.payload.Intervals,
			Score:     c.score,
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

	logSkipped(malformed, len(points), space)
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
// identical queries; the key carries instructionVersion, so a prompt change
// ages the old vectors out on its own.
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

// loadVideoRows serves the visual path, which filters candidates after the
// vector query rather than in SQL.
func (s *VisualService) loadVideoRows(ctx context.Context, ids []uint64) (map[uint64]videoRow, error) {
	return loadVideoRows(ctx, s.db, ids, nil)
}
