package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/subtitle"
)

type Filters struct {
	CreatorID   *uint64 `json:"creator_id"`
	Platform    string  `json:"platform"`
	VideoItemID *uint64 `json:"video_item_id"`
	Track       string  `json:"track"` // "" | "cc" | "asr"
	FromUnix    *int64  `json:"from_unix"`
	ToUnix      *int64  `json:"to_unix"`
}

type Request struct {
	Query   string  `json:"query"`
	Filters Filters `json:"filters"`
	Page    int     `json:"page"`
}

// subtitleGroup is the cached grouped form from §5.3; metadata is attached only
// for the page being served.
type subtitleGroup struct {
	VideoItemID uint64    `json:"video_item_id"`
	Score       float64   `json:"score"`
	Hits        []HitView `json:"hits"`
}

type HitView struct {
	Track    string  `json:"track"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Score    float64 `json:"score"`
	Snippet  string  `json:"snippet"`
	HLStart  int     `json:"hl_start"`
	HLEnd    int     `json:"hl_end"`
	Spk      string  `json:"spk,omitempty"`
	JumpURL  string  `json:"jump_url,omitempty"`
}

type VideoResult struct {
	VideoItemID uint64    `json:"video_item_id"`
	CreatorID   uint64    `json:"creator_id"`
	Title       string    `json:"title"`
	PartTitle   string    `json:"part_title"`
	IngestMode  string    `json:"ingest_mode"`
	CreatorName string    `json:"creator_name"`
	Platform    string    `json:"platform"`
	CoverURL    string    `json:"cover_url"`
	DurationSec uint32    `json:"duration_sec"`
	PubTime     *string   `json:"pub_time,omitempty"`
	SourceURL   string    `json:"source_url"`
	MediaStatus string    `json:"media_status"`
	Score       float64   `json:"score"`
	Hits        []HitView `json:"hits"`
}

type Result struct {
	Items []VideoResult `json:"items"`
	Total int           `json:"total"`
	Page  int           `json:"page"`
	Size  int           `json:"size"`
}

type Service struct {
	idx        IndexStore
	db         *db.DB
	blob       *blob.Client
	cache      *redis.Client
	cfg        *db.SysConfig
	extractors *extractor.Registry
}

func NewService(idx IndexStore, database *db.DB, bl *blob.Client, cache *redis.Client, cfg *db.SysConfig, extractors *extractor.Registry) *Service {
	return &Service{
		idx:        idx,
		db:         database,
		blob:       bl,
		cache:      cache,
		cfg:        cfg,
		extractors: extractors,
	}
}

// Ping verifies underlying Elasticsearch cluster health for /readyz.
func (s *Service) Ping(ctx context.Context) error {
	if s.idx == nil {
		return nil
	}
	return s.idx.Ping(ctx)
}

// candidateDocs reads search.subtitle.candidates on each query so the BM25
// coarse-recall window is hot-configurable.
func (s *Service) candidateDocs(ctx context.Context) int {
	if s.cfg != nil {
		return s.cfg.Int(ctx, "search.subtitle.candidates", "c", DefaultCandidateDocs)
	}
	return DefaultCandidateDocs
}

// maxHits reads search.subtitle.m on each query: the Top-M window applies to
// hits before grouping.
func (s *Service) maxHits(ctx context.Context) int {
	if s.cfg != nil {
		return s.cfg.Int(ctx, "search.subtitle.m", "m", DefaultMaxHits)
	}
	return DefaultMaxHits
}

type videoRow struct {
	id          uint64
	creatorID   uint64
	title       string
	partTitle   string
	ingestMode  string
	coverKey    string
	creator     string
	platform    string
	durationSec uint32
	pubTime     *string
	sourceURL   string
	ccStatus    string
	ccKey       string
	asrStatus   string
	asrKey      string
	spriteKey   string
	mediaStatus string
}

func (s *Service) presignGet(key string, now time.Time) string {
	if s.blob == nil || key == "" {
		return ""
	}
	return s.blob.PresignGet(key, now)
}

const (
	searchCacheTTL = 5 * time.Minute
	maxVideos      = 1000
)

// DefaultMaxHits is the unconfigured search.subtitle.m window. The management
// API reports it as the key's default, so both sides must read this constant.
const DefaultMaxHits = 2000

// Query is the cached entry point: the whole grouped list is stored per query,
// and pagination slices it, so page N never re-runs the scoring pipeline.
func (s *Service) Query(ctx context.Context, req Request) (Result, error) {
	terms := SplitTerms(req.Query)
	if req.Page < 1 {
		req.Page = 1
	}
	if len(terms) == 0 {
		return Result{Items: []VideoResult{}, Page: req.Page, Size: VideosPerPage}, nil
	}

	groups, err := s.groups(ctx, terms, req.Filters)
	if err != nil {
		return Result{}, err
	}
	start, end := pageBounds(len(groups), req.Page)
	items, err := s.attachMeta(ctx, groups[start:end])
	if err != nil {
		return Result{}, err
	}
	return Result{Items: items, Total: len(groups), Page: req.Page, Size: VideosPerPage}, nil
}

// groups returns the cached grouped list, computing it on a miss.
func (s *Service) groups(ctx context.Context, terms []string, f Filters) ([]subtitleGroup, error) {
	key := s.cacheKey(ctx, terms, f)
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var groups []subtitleGroup
			if json.Unmarshal(raw, &groups) == nil {
				return groups, nil
			}
		}
	}

	groups, err := s.compute(ctx, terms, f)
	if err != nil {
		return nil, err
	}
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

// attachMeta fills one page with video rows; videos deleted since the list was
// cached drop out.
func (s *Service) attachMeta(ctx context.Context, groups []subtitleGroup) ([]VideoResult, error) {
	now := time.Now()
	return attachVideoMeta(ctx, s.db, groups,
		func(g subtitleGroup) uint64 { return g.VideoItemID },
		func(g subtitleGroup, v videoRow) VideoResult {
			hits := make([]HitView, len(g.Hits))
			copy(hits, g.Hits)
			for i := range hits {
				hits[i].JumpURL = s.extractors.RenderURL(v.platform, v.sourceURL, int(hits[i].StartSec))
			}
			return VideoResult{
				VideoItemID: g.VideoItemID,
				CreatorID:   v.creatorID,
				Title:       v.title,
				PartTitle:   v.partTitle,
				IngestMode:  v.ingestMode,
				CreatorName: v.creator,
				Platform:    v.platform,
				CoverURL:    s.presignGet(v.coverKey, now),
				DurationSec: v.durationSec,
				PubTime:     v.pubTime,
				SourceURL:   v.sourceURL,
				MediaStatus: v.mediaStatus,
				Score:       g.Score,
				Hits:        hits,
			}
		})
}

func (s *Service) cacheKey(ctx context.Context, terms []string, f Filters) string {
	digest := sha256.Sum256([]byte(strings.Join(terms, " ")))
	filters, _ := json.Marshal(f)
	fdigest := sha256.Sum256(filters)
	return fmt.Sprintf(
		"upseek:search:subtitle:%d:%d:%s:%s",
		s.candidateDocs(ctx),
		s.maxHits(ctx),
		hex.EncodeToString(digest[:]),
		hex.EncodeToString(fdigest[:]),
	)
}

// compute runs the subtitle pipeline: recall, per-document scoring, anchor
// restoration and video-level grouping.
func (s *Service) compute(ctx context.Context, terms []string, f Filters) ([]subtitleGroup, error) {
	ids, err := s.recall(ctx, terms, s.candidateDocs(ctx), f)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []subtitleGroup{}, nil
	}

	type docRef struct {
		videoID uint64
		track   string
	}
	refs := make([]docRef, 0, len(ids))
	vids := make([]uint64, 0, len(ids))
	seen := map[uint64]struct{}{}
	for _, id := range ids {
		parts := strings.SplitN(id, ":", 2)
		if len(parts) != 2 {
			continue
		}
		var vid uint64
		if _, err := fmt.Sscanf(parts[0], "%d", &vid); err != nil {
			continue
		}
		if f.Track != "" && parts[1] != f.Track {
			continue
		}
		if f.VideoItemID != nil && vid != *f.VideoItemID {
			continue
		}
		refs = append(refs, docRef{videoID: vid, track: parts[1]})
		if _, ok := seen[vid]; !ok {
			seen[vid] = struct{}{}
			vids = append(vids, vid)
		}
	}
	if len(refs) == 0 {
		return []subtitleGroup{}, nil
	}

	videos, err := s.loadVideos(ctx, vids, f)
	if err != nil {
		return nil, err
	}

	idf := s.buildIDF(ctx, terms)

	// §5.1 scores lightweight NormSeq strings first via a single Redis MGet on
	// immutable S3 subtitle keys, keeps only Top-M hits, and lazily loads
	// Anchors+Segments for surviving tracks.
	ready := make([]readyTrack, 0, len(refs))
	for _, ref := range refs {
		v, ok := videos[ref.videoID]
		if !ok {
			continue
		}
		status, subKey := v.ccStatus, v.ccKey
		if ref.track == "asr" {
			status, subKey = v.asrStatus, v.asrKey
		}
		if status != "READY" || subKey == "" {
			continue
		}
		ready = append(ready, readyTrack{videoID: ref.videoID, track: ref.track, subKey: subKey})
	}
	if len(ready) == 0 {
		return []subtitleGroup{}, nil
	}

	seqs, preloadedDocs := s.loadNormSeqs(ctx, ready)

	var pending []pendingHit
	for _, rt := range ready {
		normSeq, ok := seqs[rt.subKey]
		if !ok || normSeq == "" {
			continue
		}
		frags := FindFragments(terms, normSeq, idf)
		for _, h := range ScoreWindows(frags, terms, idf) {
			pending = append(pending, pendingHit{
				videoID: rt.videoID,
				track:   rt.track,
				subKey:  rt.subKey,
				hit:     h,
			})
		}
	}
	if len(pending) == 0 {
		return []subtitleGroup{}, nil
	}
	sort.SliceStable(pending, func(i, j int) bool { return pending[i].hit.Score > pending[j].hit.Score })
	if limit := s.maxHits(ctx); limit > 0 && len(pending) > limit {
		pending = pending[:limit]
	}

	survivingDocs := s.loadSurvivingDocs(ctx, pending, preloadedDocs)

	byVideo := make(map[uint64]*subtitleGroup)
	for _, ph := range pending {
		doc, ok := survivingDocs[ph.subKey]
		if !ok {
			continue
		}
		view, ok := s.toView(doc, ph.hit)
		if !ok {
			continue
		}
		view.Track = ph.track
		res, ok := byVideo[ph.videoID]
		if !ok {
			res = &subtitleGroup{VideoItemID: ph.videoID}
			byVideo[ph.videoID] = res
		}
		res.Hits = append(res.Hits, view)
		if view.Score > res.Score {
			res.Score = view.Score
		}
	}

	groups := make([]subtitleGroup, 0, len(byVideo))
	for _, v := range byVideo {
		sort.Slice(v.Hits, func(i, j int) bool { return v.Hits[i].Score > v.Hits[j].Score })
		groups = append(groups, *v)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Score != groups[j].Score {
			return groups[i].Score > groups[j].Score
		}
		return groups[i].VideoItemID > groups[j].VideoItemID
	})

	return groups, nil
}

// RemoveVideo drops the metadata document and both subtitle track documents
// across both Elasticsearch indices in one _bulk round-trip. Redis subtitle
// caches are keyed by immutable (NormVersion, sub_key) and never go stale.
func (s *Service) RemoveVideo(ctx context.Context, videoID uint64) error {
	if s.idx == nil {
		return nil
	}
	if err := s.idx.DeleteVideo(ctx, videoID); err != nil {
		return fmt.Errorf("RemoveVideo: %w", err)
	}
	return nil
}

// maxMetaIDs bounds one meta recall (matching Java EsIndexService.MAX_META_IDS
// and the Elasticsearch max_result_window setting).
const maxMetaIDs = 10000

// IndexMeta writes the static recall document for one video, covering title,
// partTitle, tags, and offline platform ID tokens (falling back to sourceURL
// only when no extractor tokens exist), followed by a post-write MySQL
// existence check to prevent concurrent delete resurrection (DESIGN_v2 §6.2).
func (s *Service) IndexMeta(ctx context.Context, videoID uint64, title, partTitle, sourceURL string, tags []string, m Meta) error {
	if s.idx == nil {
		return nil
	}
	var tokens []string
	if s.extractors != nil {
		tokens = s.extractors.SearchTokens(sourceURL)
	}
	parts := make([]string, 0, 3+len(tags)+len(tokens))
	seen := make(map[string]struct{}, 3+len(tags)+len(tokens))
	add := func(raw string) {
		text := Normalize(strings.TrimSpace(raw))
		if text == "" {
			return
		}
		if _, dup := seen[text]; dup {
			return
		}
		seen[text] = struct{}{}
		parts = append(parts, text)
	}
	add(title)
	add(partTitle)
	for _, tag := range tags {
		add(tag)
	}
	if len(tokens) > 0 {
		for _, tok := range tokens {
			add(tok)
		}
	} else {
		add(sourceURL)
	}
	if err := s.idx.UpsertMeta(ctx, videoID, parts, m); err != nil {
		return err
	}
	if s.db != nil && !videoExists(ctx, s.db.DB, videoID) {
		_ = s.idx.DeleteVideo(ctx, videoID)
	}
	return nil
}

// SplitMetaTerms splits a catalog search query into normalized terms for
// RecallMeta, canonicalizing pasted platform URLs (stripping tracking query
// strings and converting av/page URLs to canonical ID tokens) before applying
// maxQueryRunes.
func (s *Service) SplitMetaTerms(rawQuery string) []string {
	raw := strings.Fields(rawQuery)
	out := make([]string, 0, len(raw))
	budget := maxQueryRunes
	for _, field := range raw {
		if budget <= 0 {
			break
		}
		candidate := field
		if s.extractors != nil && extractor.IsHTTPURL(field) {
			if tokens := s.extractors.SearchTokens(field); len(tokens) > 0 {
				candidate = tokens[0]
			}
		}
		term := Normalize(candidate)
		if term == "" {
			continue
		}
		runes := []rune(term)
		if len(runes) > budget {
			runes = runes[:budget]
		}
		budget -= len(runes)
		out = append(out, string(runes))
	}
	return out
}

// RecallMeta returns the videos whose meta document contains every term as a
// contiguous run: the same substring semantics LIKE had. Phrase queries are
// exact here because RuneNGramTokenizer stores one position per rune offset,
// whereas a plain OR of grams also matches scattered fragments.
func (s *Service) RecallMeta(ctx context.Context, terms []string) ([]uint64, error) {
	return s.RecallMetaFiltered(ctx, terms, Filters{})
}

// RecallMetaFiltered pushes creator/platform/date filters directly into
// Elasticsearch alongside match_phrase n-gram conjunction on upseek_video_meta_v{N}.
func (s *Service) RecallMetaFiltered(ctx context.Context, terms []string, f Filters) ([]uint64, error) {
	if s.idx == nil || len(terms) == 0 {
		return nil, nil
	}
	fNoTrack := f
	fNoTrack.Track = ""
	return s.idx.RecallMeta(ctx, terms, maxMetaIDs, fNoTrack)
}

// SyncMeta repairs upseek_video_meta_v{N} when its count drifts from video_item
// and purges any ghost ES meta documents deleted while ES was unreachable.
func (s *Service) SyncMeta(ctx context.Context) (int, error) {
	if s.idx == nil {
		return 0, nil
	}
	if err := s.idx.EnsureIndices(ctx); err != nil {
		return 0, err
	}
	var dbCount int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM video_item").Scan(&dbCount); err != nil {
		return 0, err
	}
	esCount, err := s.idx.MetaCount(ctx)
	if err != nil {
		return 0, err
	}
	if dbCount == esCount {
		return 0, nil
	}
	rs, err := s.db.QueryContext(ctx,
		`SELECT v.id, v.title, v.part_title, v.source_url, v.tags_json, v.creator_id, COALESCE(c.platform, ''),
		        COALESCE(UNIX_TIMESTAMP(v.pub_time), 0)
		   FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rs.Close() }()
	dbIDs := make(map[uint64]struct{})
	n := 0
	for rs.Next() {
		var (
			id        uint64
			title     string
			partTitle string
			sourceURL string
			tagsJSON  []byte
			creatorID uint64
			platform  string
			pubTS     int64
		)
		if err := rs.Scan(&id, &title, &partTitle, &sourceURL, &tagsJSON, &creatorID, &platform, &pubTS); err != nil {
			return n, err
		}
		dbIDs[id] = struct{}{}
		var tags []string
		if len(tagsJSON) > 0 {
			_ = json.Unmarshal(tagsJSON, &tags)
		}
		if err := s.IndexMeta(ctx, id, title, partTitle, sourceURL, tags, Meta{CreatorID: creatorID, Platform: platform, PubTS: pubTS}); err != nil {
			return n, err
		}
		n++
	}
	if err := rs.Err(); err != nil {
		return n, err
	}
	if existingIDs, lerr := s.idx.ListMetaIDs(ctx, maxMetaIDs); lerr == nil {
		for _, rawID := range existingIDs {
			esID, perr := strconv.ParseUint(rawID, 10, 64)
			if perr != nil {
				_ = s.idx.DeleteMetaID(ctx, rawID)
				continue
			}
			if _, ok := dbIDs[esID]; !ok {
				_ = s.idx.DeleteVideo(ctx, esID)
			}
		}
	}
	return n, nil
}

func (s *Service) recall(ctx context.Context, terms []string, limit int, f Filters) ([]string, error) {
	if s.idx == nil {
		return nil, nil
	}
	return s.idx.RecallSubtitles(ctx, terms, limit, f)
}

// loadVideos applies the request filters in SQL, then hands the ids to the
// shared reader both search paths use.
func (s *Service) loadVideos(ctx context.Context, ids []uint64, f Filters) (map[uint64]videoRow, error) {
	return loadVideoRows(ctx, s.db, ids, &f)
}

func (s *Service) buildIDF(ctx context.Context, terms []string) IDFFunc {
	if s.idx == nil {
		return func(string, int) float64 { return 1 }
	}
	return s.idx.BuildIDF(ctx, terms)
}

func videoExists(ctx context.Context, database *sql.DB, videoID uint64) bool {
	if database == nil {
		return true
	}
	var one int
	err := database.QueryRowContext(ctx, "SELECT 1 FROM video_item WHERE id = ?", videoID).Scan(&one)
	return !errors.Is(err, sql.ErrNoRows)
}

type readyTrack struct {
	videoID uint64
	track   string
	subKey  string
}

type pendingHit struct {
	videoID uint64
	track   string
	subKey  string
	hit     Hit
}

func subseqCacheKey(subKey string) string {
	return fmt.Sprintf("upseek:subseq:v%d:%s", CurrentNormVersion, subKey)
}

func subdocCacheKey(subKey string) string {
	return fmt.Sprintf("upseek:subdoc:v%d:%s", CurrentNormVersion, subKey)
}

// TODO: 若后续高并发检索场景下需进一步消除本地 Redis MGet 的单次网络往返，可引入
// github.com/maypok86/otter 按字节权重（cost = len(normSeq)，如 32 MiB 上限）挂一层只读
// 进程内 L1 缓存；直接复用不可变键 (CurrentNormVersion, subKey)，天然免主动失效，切勿手写锁链表 LRU。
//
// loadNormSeqs resolves pure UTF-8 NormSeq strings for candidate scoring via a
// single Redis MGet on immutable S3 keys (upseek:subseq:v{ver}:{sub_key}),
// falling back to loadDoc on cold misses.
func (s *Service) loadNormSeqs(ctx context.Context, ready []readyTrack) (map[string]string, map[string]Doc) {
	unique := make([]readyTrack, 0, len(ready))
	seen := make(map[string]struct{}, len(ready))
	for _, rt := range ready {
		if _, dup := seen[rt.subKey]; dup {
			continue
		}
		seen[rt.subKey] = struct{}{}
		unique = append(unique, rt)
	}

	seqs := make(map[string]string, len(unique))
	docs := make(map[string]Doc)
	var cold []readyTrack
	if s.cache != nil && len(unique) > 0 {
		keys := make([]string, len(unique))
		for i, rt := range unique {
			keys[i] = subseqCacheKey(rt.subKey)
		}
		if vals, err := s.cache.MGet(ctx, keys...).Result(); err == nil && len(vals) == len(unique) {
			for i, rt := range unique {
				raw, ok := vals[i].(string)
				if !ok || raw == "" {
					cold = append(cold, rt)
					continue
				}
				seqs[rt.subKey] = raw
			}
		} else {
			cold = unique
		}
	} else {
		cold = unique
	}

	for _, rt := range cold {
		doc, err := s.loadDoc(ctx, rt.videoID, rt.track, rt.subKey)
		if err != nil {
			continue
		}
		seqs[rt.subKey] = doc.NormSeq
		docs[rt.subKey] = doc
	}
	return seqs, docs
}

func (s *Service) loadSurvivingDocs(ctx context.Context, pending []pendingHit, preloaded map[string]Doc) map[string]Doc {
	out := make(map[string]Doc, len(preloaded)+16)
	for k, d := range preloaded {
		out[k] = d
	}
	var misses []readyTrack
	seen := make(map[string]struct{}, len(pending))
	for _, ph := range pending {
		if _, ok := out[ph.subKey]; ok {
			continue
		}
		if _, ok := seen[ph.subKey]; ok {
			continue
		}
		seen[ph.subKey] = struct{}{}
		misses = append(misses, readyTrack{videoID: ph.videoID, track: ph.track, subKey: ph.subKey})
	}
	if len(misses) == 0 {
		return out
	}

	var cold []readyTrack
	if s.cache != nil {
		keys := make([]string, len(misses))
		for i, rt := range misses {
			keys[i] = subdocCacheKey(rt.subKey)
		}
		if vals, err := s.cache.MGet(ctx, keys...).Result(); err == nil && len(vals) == len(misses) {
			for i, rt := range misses {
				raw, ok := vals[i].(string)
				if !ok || raw == "" {
					cold = append(cold, rt)
					continue
				}
				var d Doc
				if json.Unmarshal([]byte(raw), &d) != nil {
					cold = append(cold, rt)
					continue
				}
				out[rt.subKey] = d
			}
		} else {
			cold = misses
		}
	} else {
		cold = misses
	}

	for _, rt := range cold {
		if d, err := s.loadDoc(ctx, rt.videoID, rt.track, rt.subKey); err == nil {
			out[rt.subKey] = d
		}
	}
	return out
}

// loadDoc reads the S3 subtitle object and caches both the raw UTF-8 NormSeq
// string and full Doc under immutable (NormVersion, subKey) keys in redis-cache.
func (s *Service) loadDoc(ctx context.Context, videoID uint64, track, subKey string) (Doc, error) {
	docKey := subdocCacheKey(subKey)
	seqKey := subseqCacheKey(subKey)
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, docKey).Bytes(); err == nil {
			var d Doc
			if json.Unmarshal(raw, &d) == nil {
				_ = s.cache.Set(ctx, seqKey, d.NormSeq, 24*time.Hour).Err()
				return d, nil
			}
		}
	}
	raw, err := s.blob.GetBytes(ctx, subKey)
	if err != nil {
		return Doc{}, err
	}
	var segs []subtitle.Segment
	if err := json.Unmarshal(raw, &segs); err != nil {
		return Doc{}, err
	}
	d := BuildDoc(videoID, track, segs)
	d.Key = subKey
	if s.cache != nil {
		_ = s.cache.Set(ctx, seqKey, d.NormSeq, 24*time.Hour).Err()
		if enc, err := json.Marshal(d); err == nil {
			_ = s.cache.Set(ctx, docKey, enc, 24*time.Hour).Err()
		}
	}
	return d, nil
}

// toView maps a doc window back to seconds and original text.
func (s *Service) toView(doc Doc, h Hit) (HitView, bool) {
	start := anchorAt(doc.Anchors, h.Start)
	end := anchorAt(doc.Anchors, h.End-1)
	if start == nil || end == nil {
		return HitView{}, false
	}
	text, hlStart, hlEnd := snippetWindow(doc, start.SegIdx, end.SegIdx)
	return HitView{
		StartSec: float64(start.StartMs) / 1000,
		EndSec:   float64(end.EndMs) / 1000,
		Score:    h.Score,
		Snippet:  text,
		HLStart:  hlStart,
		HLEnd:    hlEnd,
		Spk:      start.Spk,
	}, true
}

func isFullwidthPunct(r rune) bool {
	switch r {
	case '，', '。', '！', '？', '；', '：', '、', '…', '—',
		'「', '」', '『', '』', '“', '”', '‘', '’',
		'（', '）', '《', '》', '【', '】', '〈', '〉':
		return true
	}
	return false
}

func needCueSpace(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(left)
	first, _ := utf8.DecodeRuneInString(right)
	return !isFullwidthPunct(last) && !isFullwidthPunct(first)
}

func joinCueText(left, right string) string {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" {
		return right
	}
	if right == "" {
		return left
	}
	if needCueSpace(left, right) {
		return left + " " + right
	}
	return left + right
}

// snippetWindow returns up to 80 runes of context on each side of the hit and
// the highlight offsets inside the result (§5.1). Adjacent cues without fullwidth
// punctuation are separated by a single space and truncated on cue boundaries.
func snippetWindow(doc Doc, fromSeg, toSeg int) (string, int, int) {
	if fromSeg < 0 || fromSeg >= len(doc.Segments) {
		return "", 0, 0
	}
	if toSeg >= len(doc.Segments) {
		toSeg = len(doc.Segments) - 1
	}

	before := ""
	beforeTruncated := false
	for i := fromSeg - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(doc.Segments[i].Text)
		if trimmed == "" {
			continue
		}
		candidate := joinCueText(trimmed, before)
		if r := []rune(candidate); len(r) <= snippetRunes {
			before = candidate
			continue
		} else {
			beforeTruncated = true
			if before == "" {
				before = strings.TrimSpace(string(r[len(r)-snippetRunes:]))
			}
			break
		}
	}
	if beforeTruncated && before != "" && !strings.HasPrefix(before, "…") {
		before = "…" + before
	}

	hit := ""
	for i := fromSeg; i <= toSeg; i++ {
		hit = joinCueText(hit, doc.Segments[i].Text)
	}

	after := ""
	afterTruncated := false
	for i := toSeg + 1; i < len(doc.Segments); i++ {
		trimmed := strings.TrimSpace(doc.Segments[i].Text)
		if trimmed == "" {
			continue
		}
		candidate := joinCueText(after, trimmed)
		if r := []rune(candidate); len(r) <= snippetRunes {
			after = candidate
			continue
		} else {
			afterTruncated = true
			if after == "" {
				after = strings.TrimSpace(string(r[:snippetRunes]))
			}
			break
		}
	}
	if afterTruncated && after != "" && !strings.HasSuffix(after, "…") {
		after += "…"
	}

	prefix := before
	if needCueSpace(prefix, hit) {
		prefix += " "
	}
	hlStart := utf8.RuneCountInString(prefix)
	out := prefix + hit
	hlEnd := hlStart + utf8.RuneCountInString(hit)
	if after != "" {
		if out == "" {
			out = after
		} else if needCueSpace(out, after) {
			out += " " + after
		} else {
			out += after
		}
	}
	return out, hlStart, hlEnd
}

func anchorAt(anchors []Anchor, pos int) *Anchor {
	i := sort.Search(len(anchors), func(i int) bool { return anchors[i].SeqEnd > pos })
	if i < len(anchors) && anchors[i].SeqStart <= pos {
		return &anchors[i]
	}
	return nil
}
