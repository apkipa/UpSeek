package search

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"upseek/internal/blob"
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
}

type Interval struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

// VisualFramePayload is the Qdrant point payload schema from DESIGN_v2 §6.2.
// Master ensures at most one active point set per video_item_id via
// DeleteByFilter + Upsert on settlement, so no visual_ver field or SQL
// generation filter is needed on the query path.
type VisualFramePayload struct {
	VideoItemID uint64     `json:"video_item_id"`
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
	CreatorID   uint64      `json:"creator_id"`
	Title       string      `json:"title"`
	PartTitle   string      `json:"part_title"`
	IngestMode  string      `json:"ingest_mode"`
	CreatorName string      `json:"creator_name"`
	Platform    string      `json:"platform"`
	CoverURL    string      `json:"cover_url"`
	SpriteURL   string      `json:"sprite_url,omitempty"`
	DurationSec uint32      `json:"duration_sec"`
	PubTime     *string     `json:"pub_time,omitempty"`
	SourceURL   string      `json:"source_url"`
	MediaStatus string      `json:"media_status"`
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
	vectors    *vector.Client
	db         *db.DB
	blob       *blob.Client
	cache      *redis.Client
	cfg        *db.SysConfig
	extractors *extractor.Registry
	k          int
	inflight   singleflight.Group
}

func NewVisualService(v *vector.Client, database *db.DB, cache *redis.Client, cfg *db.SysConfig, extractors *extractor.Registry, k int) *VisualService {
	if k <= 0 {
		k = DefaultVisualK
	}
	return &VisualService{vectors: v, db: database, cache: cache, cfg: cfg, extractors: extractors, k: k}
}

func (s *VisualService) WithBlob(bl *blob.Client) *VisualService {
	s.blob = bl
	return s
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
const DefaultVisualK = 1000

// KeyVisualPrompts stores hot-editable query-side instructions for visual search.
const KeyVisualPrompts = "search.visual.prompts"

// Default visual query-side instructions (DESIGN_v2 §5.2, DECISIONS.md).
// Values are stored trimmed so admin inputs never carry invisible trailing
// whitespace; joining with query text adds a single space when non-empty.
//
// Each default aligns with Tencent/WeMM-Embedding's mmeb_v3_eval templates
// while substituting only the target noun ("video frame"), keeping all three
// in-distribution without self-coined spatial operators such as "contains this
// cropped region" (MMEB I-VG only trained reverse full_image+text -> cropped_box,
// so cropped->full causes a 41.8 deg OOD skew and full-image self-attraction):
//   - Text: aligns with msvd/vidore retrieval prompts ("Retrieve/Find...").
//   - Image: mirrors infer.DocumentInstruction symmetrically (0 deg subspace).
//   - Image+Text: adapts momentseeker_dataset.py TASK_INST_QRY_IMG
//     ("Select the video clip that aligns with the given text and image:").
const (
	DefaultVisualTextPrompt      = "Find the video frame that matches this description:"
	DefaultVisualImagePrompt     = infer.DocumentInstruction
	DefaultVisualImageTextPrompt = "Select the video frame that aligns with the given text and image:"
)

// VisualPrompts configures query-side encoding instructions per modality.
// Candidate-frame DocumentInstruction is deliberately separate and not hot-edited.
type VisualPrompts struct {
	Text      string `json:"text"`
	Image     string `json:"image"`
	ImageText string `json:"image_text"`
}

// DefaultVisualPrompts is used when search.visual.prompts is absent from sys_config.
var DefaultVisualPrompts = VisualPrompts{
	Text:      DefaultVisualTextPrompt,
	Image:     DefaultVisualImagePrompt,
	ImageText: DefaultVisualImageTextPrompt,
}

func (p VisualPrompts) normalized() VisualPrompts {
	return VisualPrompts{
		Text:      strings.TrimSpace(p.Text),
		Image:     strings.TrimSpace(p.Image),
		ImageText: strings.TrimSpace(p.ImageText),
	}
}

// version fingerprints the three normalized prompts and becomes part of every
// query cache key: editing a prompt starts a new key space instead of serving
// vectors or hits encoded with the old instruction.
func (p VisualPrompts) version() string {
	n := p.normalized()
	sum := sha256.Sum256([]byte(n.Text + "\n" + n.Image + "\n" + n.ImageText))
	return hex.EncodeToString(sum[:4])
}

func formatTextPrompt(prompt, text string) string {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return text
	}
	return p + " " + text
}

func (s *VisualService) prompts(ctx context.Context) VisualPrompts {
	out := DefaultVisualPrompts
	if s.cfg == nil {
		return out.normalized()
	}
	raw, err := s.cfg.Get(ctx, KeyVisualPrompts)
	if err != nil {
		return out.normalized()
	}
	var obj struct {
		Text      *string `json:"text"`
		Image     *string `json:"image"`
		ImageText *string `json:"image_text"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return out.normalized()
	}
	if obj.Text != nil {
		out.Text = *obj.Text
	}
	if obj.Image != nil {
		out.Image = *obj.Image
	}
	if obj.ImageText != nil {
		out.ImageText = *obj.ImageText
	}
	return out.normalized()
}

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

	prompts := s.prompts(ctx)
	ver := prompts.version()
	digest := queryDigest(imageBytes, text)
	vec, err := s.cachedEmbedding(ctx, "upseek:emb:q:"+ver+":"+visual.Space+":"+digest, visual.Embedder, prompts, imageURI, text)
	if err != nil {
		return VisualResult{}, err
	}

	limit := s.limit(ctx)
	key := "upseek:search:visual:" + ver + ":" + visual.Space + ":" + strconv.Itoa(limit) + ":" + digest + ":" + visualFiltersDigest(req.Filters)
	groups, err := s.groups(ctx, key, visual.Space, vec, req.Filters, limit)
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
func (s *VisualService) groups(ctx context.Context, key, space string, vec []float32, f Filters, limit int) ([]visualGroup, error) {
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var groups []visualGroup
			if json.Unmarshal(raw, &groups) == nil {
				return groups, nil
			}
		}
	}

	points, err := s.vectors.Query(ctx, "visual_frames_"+space, vec, buildVisualFilter(f), limit, nil)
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

	byVideo := make(map[uint64]*visualGroup, len(candidates))
	for _, c := range candidates {
		vid := c.payload.VideoItemID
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
	now := time.Now()
	return attachVideoMeta(ctx, s.db, groups,
		func(g visualGroup) uint64 { return g.VideoItemID },
		func(g visualGroup, row videoRow) VisualVideo {
			hits := make([]VisualHit, len(g.Hits))
			copy(hits, g.Hits)
			for i := range hits {
				hits[i].JumpURL = s.extractors.RenderURL(row.platform, row.sourceURL, int(hits[i].RepSec))
			}
			return VisualVideo{
				VideoItemID: g.VideoItemID,
				CreatorID:   row.creatorID,
				Title:       row.title,
				PartTitle:   row.partTitle,
				IngestMode:  row.ingestMode,
				CreatorName: row.creator,
				Platform:    row.platform,
				CoverURL:    s.blob.PresignGet(row.coverKey, now),
				SpriteURL:   s.blob.PresignGet(row.spriteKey, now),
				DurationSec: row.durationSec,
				PubTime:     row.pubTime,
				SourceURL:   row.sourceURL,
				MediaStatus: row.mediaStatus,
				Score:       g.Score,
				Hits:        hits,
			}
		})
}

const singleflightEmbedTimeout = 2 * time.Minute

// cachedEmbedding keeps the query vector for 24h and collapses concurrent
// identical queries; the key carries the normalized prompts' version hash, so
// a prompt change ages the old vectors out on its own. Shared in-flight work
// is decoupled from the leader's request cancellation so one aborted client
// cannot fail coalesced waiters or abort cache population.
func (s *VisualService) cachedEmbedding(ctx context.Context, key string, embedder infer.Embedder, prompts VisualPrompts, image, text string) ([]float32, error) {
	dim := embedder.Dimension()
	if vec, ok := s.readEmbedding(ctx, key, dim); ok {
		return vec, nil
	}
	ch := s.inflight.DoChan(key, func() (any, error) {
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightEmbedTimeout)
		defer cancel()

		if vec, ok := s.readEmbedding(opCtx, key, dim); ok {
			return vec, nil
		}
		var (
			vec []float32
			err error
		)
		switch {
		case image != "" && text != "":
			vec, err = embedder.EmbedImage(opCtx, image, formatTextPrompt(prompts.ImageText, text))
		case image != "":
			vec, err = embedder.EmbedImage(opCtx, image, strings.TrimSpace(prompts.Image))
		default:
			vec, err = embedder.EmbedText(opCtx, formatTextPrompt(prompts.Text, text))
		}
		if err != nil {
			return nil, err
		}
		if s.cache != nil {
			_ = s.cache.Set(opCtx, key, encodeEmbedding(vec), 24*time.Hour).Err()
		}
		return vec, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]float32), nil
	}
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

// RemoveVideo drops every point of the video from every registered space plus
// any explicitly supplied historical space (e.g. a deleted model entry). An
// error on one collection does not hide the others' results.
func (s *VisualService) RemoveVideo(ctx context.Context, videoID uint64, extraSpaces ...string) error {
	if s.vectors == nil {
		return nil
	}
	var firstErr error
	seen := map[string]bool{}
	var spaces []string
	if s.cfg != nil {
		if _, err := s.cfg.Get(ctx, providers.KeyVisual); err != nil && err != db.ErrConfigNotFound {
			firstErr = err
		}
		for _, sp := range providers.VisualSpaces(ctx, s.cfg) {
			if sp != "" && !seen[sp] {
				seen[sp] = true
				spaces = append(spaces, sp)
			}
		}
	}
	for _, sp := range extraSpaces {
		if sp != "" && !seen[sp] {
			seen[sp] = true
			spaces = append(spaces, sp)
		}
	}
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
