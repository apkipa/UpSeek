package search

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
	index "github.com/blevesearch/bleve_index_api"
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
	Title       string    `json:"title"`
	CreatorName string    `json:"creator_name"`
	Platform    string    `json:"platform"`
	CoverHash   string    `json:"cover_hash"`
	DurationSec uint32    `json:"duration_sec"`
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
	idx        bleve.Index
	db         *db.DB
	blob       *blob.Client
	cache      *redis.Client
	cfg        *db.SysConfig
	extractors *extractor.Registry
}

func NewService(idx bleve.Index, database *db.DB, bl *blob.Client, cache *redis.Client, cfg *db.SysConfig, extractors *extractor.Registry) *Service {
	return &Service{idx: idx, db: database, blob: bl, cache: cache, cfg: cfg, extractors: extractors}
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
	title       string
	coverHash   string
	creator     string
	platform    string
	durationSec uint32
	sourceURL   string
	ccStatus    string
	ccHash      string
	asrStatus   string
	asrHash     string
	mediaStatus string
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
	key := s.cacheKey(terms, f)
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
				Title:       v.title,
				CreatorName: v.creator,
				Platform:    v.platform,
				CoverHash:   v.coverHash,
				DurationSec: v.durationSec,
				SourceURL:   v.sourceURL,
				MediaStatus: v.mediaStatus,
				Score:       g.Score,
				Hits:        hits,
			}
		})
}

func (s *Service) cacheKey(terms []string, f Filters) string {
	digest := sha256.Sum256([]byte(strings.Join(terms, " ")))
	filters, _ := json.Marshal(f)
	fdigest := sha256.Sum256(filters)
	return "upseek:search:subtitle:" + hex.EncodeToString(digest[:]) + ":" + hex.EncodeToString(fdigest[:])
}

// filterQuery turns the API filters into Bleve conjuncts so recall is not
// limited by post-filtering (§6.2 fields).
func filterQuery(f Filters) query.Query {
	var parts []query.Query
	if f.Track != "" {
		q := bleve.NewTermQuery(f.Track)
		q.SetField("track")
		parts = append(parts, q)
	}
	if f.Platform != "" {
		q := bleve.NewTermQuery(f.Platform)
		q.SetField("platform")
		parts = append(parts, q)
	}
	if f.CreatorID != nil {
		parts = append(parts, numericRangeQuery("creator_id", float64(*f.CreatorID), float64(*f.CreatorID)))
	}
	if f.FromUnix != nil || f.ToUnix != nil {
		min, max := math.Inf(-1), math.Inf(1)
		if f.FromUnix != nil {
			min = float64(*f.FromUnix)
		}
		if f.ToUnix != nil {
			max = float64(*f.ToUnix)
		}
		parts = append(parts, numericRangeQuery("pub_ts", min, max))
	}
	if len(parts) == 0 {
		return nil
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return bleve.NewConjunctionQuery(parts...)
}

func numericRangeQuery(field string, min, max float64) query.Query {
	inc := true
	q := bleve.NewNumericRangeInclusiveQuery(&min, &max, &inc, &inc)
	q.SetField(field)
	return q
}

// compute runs the subtitle pipeline: recall, per-document scoring, anchor
// restoration and video-level grouping.
// recallVideo resolves the two track documents by id instead of running the
// disjunction (§5.1 step 3.1).
func (s *Service) recallVideo(_ context.Context, videoID uint64, track string) []string {
	var ids []string
	for _, t := range []string{"cc", "asr"} {
		if track != "" && track != t {
			continue
		}
		id := fmt.Sprintf("%d:%s", videoID, t)
		if doc, err := s.idx.Document(id); err == nil && doc != nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Service) compute(ctx context.Context, terms []string, f Filters) ([]subtitleGroup, error) {
	ids, err := s.recall(ctx, terms, candidateDocs, f)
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

	reader, err := s.newReader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	idf := s.idfFunc(ctx, reader)

	// §5.1 keeps only the Top-M hits before grouping; the cap is per request and
	// reads search.subtitle.m so it stays hot-configurable.
	type scoredHit struct {
		videoID uint64
		view    HitView
	}
	var scored []scoredHit
	for _, ref := range refs {
		v, ok := videos[ref.videoID]
		if !ok {
			continue
		}
		status, hashHex := v.ccStatus, v.ccHash
		if ref.track == "asr" {
			status, hashHex = v.asrStatus, v.asrHash
		}
		if status != "READY" || hashHex == "" {
			continue
		}
		doc, err := s.loadDoc(ctx, ref.videoID, ref.track, hashHex)
		if err != nil {
			continue
		}
		frags := FindFragments(terms, doc.NormSeq, idf)
		for _, h := range ScoreWindows(frags, terms, idf) {
			view, ok := s.toView(doc, h)
			if !ok {
				continue
			}
			view.Track = ref.track
			scored = append(scored, scoredHit{videoID: ref.videoID, view: view})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].view.Score > scored[j].view.Score })
	if limit := s.maxHits(ctx); limit > 0 && len(scored) > limit {
		scored = scored[:limit]
	}

	byVideo := make(map[uint64]*subtitleGroup)
	for _, sh := range scored {
		res, ok := byVideo[sh.videoID]
		if !ok {
			res = &subtitleGroup{VideoItemID: sh.videoID}
			byVideo[sh.videoID] = res
		}
		res.Hits = append(res.Hits, sh.view)
		if sh.view.Score > res.Score {
			res.Score = sh.view.Score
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

// RemoveVideo drops both track documents and their cached SubtitleDocs.
func (s *Service) RemoveVideo(ctx context.Context, videoID uint64) error {
	for _, track := range []string{"cc", "asr", MetaTrack} {
		if err := Remove(s.idx, videoID, track); err != nil {
			return fmt.Errorf("RemoveVideo: %w", err)
		}
		if s.cache != nil {
			_ = s.cache.Del(ctx, fmt.Sprintf("upseek:subdoc:%d:%s", videoID, track)).Err()
		}
	}
	return nil
}

// termQuery builds an exact term lookup on one keyword field.
func termQuery(field, value string) query.Query {
	q := bleve.NewTermQuery(value)
	q.SetField(field)
	return q
}

// maxMetaIDs bounds one meta recall. A broader query returns a truncated set
// rather than failing; the alternative is scanning video_item, which is what
// the index exists to avoid.
const (
	maxMetaIDs      = 20000
	metaSchemaDocID = "_schema:meta_v2"
)

// IndexMeta writes the recall-only document for one video, covering title,
// partTitle, tags, canonical sourceURL, and offline platform ID tokens (e.g.
// both BV and av forms on Bilibili, 11-char video_id on YouTube).
func (s *Service) IndexMeta(videoID uint64, title, partTitle, sourceURL string, tags []string, m Meta) error {
	tokens := s.extractors.SearchTokens(sourceURL)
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
	add(sourceURL)
	for _, tok := range tokens {
		add(tok)
	}
	return UpsertMeta(s.idx, videoID, parts, m)
}

// SplitMetaTerms splits a catalog search query into normalized terms for
// RecallMeta, canonicalizing pasted platform URLs (stripping tracking query
// strings and converting av URLs to BV tokens) before applying maxQueryRunes.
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
			if ext := s.extractors.For(field); ext != nil {
				if ids, err := ext.Analyze(field); err == nil {
					if ids.PageNo > 1 && ids.CanonicalURL != "" {
						candidate = ids.CanonicalURL
					} else if tokens := ext.SearchTokens(field); len(tokens) > 0 {
						candidate = tokens[0]
					}
				}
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
	clause := make([]query.Query, 0, len(terms)+1)
	for _, t := range terms {
		r := []rune(t)
		switch {
		case len(r) == 0:
			continue
		case len(r) == 1:
			q := bleve.NewTermQuery(string(r))
			q.SetField("g1")
			clause = append(clause, q)
		case len(r) == 2:
			clause = append(clause, bleve.NewPhraseQuery([]string{string(r)}, "g2"))
		default:
			grams := make([]string, 0, len(r)-2)
			for i := 0; i+3 <= len(r); i++ {
				grams = append(grams, string(r[i:i+3]))
			}
			clause = append(clause, bleve.NewPhraseQuery(grams, "g3"))
		}
	}
	if len(clause) == 0 {
		return nil, nil
	}
	req := bleve.NewSearchRequestOptions(
		bleve.NewConjunctionQuery(append(clause, termQuery("track", MetaTrack))...), maxMetaIDs, 0, false)
	res, err := s.idx.SearchInContext(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]uint64, 0, len(res.Hits))
	for _, h := range res.Hits {
		parts := strings.SplitN(h.ID, ":", 2)
		if len(parts) != 2 || parts[1] != MetaTrack {
			continue
		}
		var id uint64
		if _, err := fmt.Sscanf(parts[0], "%d", &id); err == nil {
			out = append(out, id)
		}
	}
	return out, nil
}

// SyncMeta repairs the meta documents when their count drifts from video_item:
// fresh index, restored backup, or an ingest whose index write failed. The
// subtitle rebuild only covers rows that have transcript tracks, so items
// without subtitles would otherwise stay unsearchable.
func (s *Service) SyncMeta(ctx context.Context) (int, error) {
	var rows int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM video_item").Scan(&rows); err != nil {
		return 0, err
	}
	res, err := s.idx.SearchInContext(ctx, bleve.NewSearchRequestOptions(termQuery("track", MetaTrack), 0, 0, false))
	if err != nil {
		return 0, err
	}
	marker, merr := s.idx.Document(metaSchemaDocID)
	if merr == nil && marker != nil && int(res.Total) == rows {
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
		var tags []string
		if len(tagsJSON) > 0 {
			_ = json.Unmarshal(tagsJSON, &tags)
		}
		if err := s.IndexMeta(id, title, partTitle, sourceURL, tags, Meta{CreatorID: creatorID, Platform: platform, PubTS: pubTS}); err != nil {
			return n, err
		}
		n++
	}
	if err := rs.Err(); err != nil {
		return n, err
	}
	if err := s.idx.Index(metaSchemaDocID, map[string]any{"track": "_schema"}); err != nil {
		return n, err
	}
	return n, nil
}

func (s *Service) recall(ctx context.Context, terms []string, limit int, f Filters) ([]string, error) {
	if f.VideoItemID != nil {
		return s.recallVideo(ctx, *f.VideoItemID, f.Track), nil
	}
	seen := make(map[string]struct{})
	var clause []query.Query
	add := func(term, field string) {
		if _, ok := seen[field+term]; ok {
			return
		}
		seen[field+term] = struct{}{}
		q := bleve.NewTermQuery(term)
		q.SetField(field)
		clause = append(clause, q)
	}
	for _, t := range terms {
		r := []rune(t)
		switch {
		case len(r) == 1:
			add(string(r), "g1")
		default:
			for i := 0; i+2 <= len(r); i++ {
				add(string(r[i:i+2]), "g2")
			}
			for i := 0; i+3 <= len(r); i++ {
				add(string(r[i:i+3]), "g3")
			}
		}
	}
	if len(clause) == 0 {
		return nil, nil
	}

	// The track restriction is part of the query, not a post-filter: meta
	// documents carry title text under the same n-gram fields, and a hit there
	// would be scored against a transcript it does not belong to.
	tracks := bleve.NewDisjunctionQuery(termQuery("track", "asr"), termQuery("track", "cc"))
	final := query.Query(bleve.NewConjunctionQuery(bleve.NewDisjunctionQuery(clause...), tracks))
	if m := filterQuery(f); m != nil {
		final = bleve.NewConjunctionQuery(final, m)
	}
	req := bleve.NewSearchRequestOptions(final, limit, 0, false)
	res, err := s.idx.SearchInContext(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, h.ID)
	}
	return out, nil
}

// loadVideos applies the request filters in SQL, then hands the ids to the
// shared reader both search paths use.
func (s *Service) loadVideos(ctx context.Context, ids []uint64, f Filters) (map[uint64]videoRow, error) {
	return loadVideoRows(ctx, s.db, ids, &f)
}

func (s *Service) newReader() (index.IndexReader, error) {
	adv, err := s.idx.Advanced()
	if err != nil {
		return nil, err
	}
	return adv.Reader()
}

func (s *Service) idfFunc(ctx context.Context, reader index.IndexReader) IDFFunc {
	total, _ := reader.DocCount()
	fields := [...]string{"", "g1", "g2", "g3"}
	type key struct {
		term string
		n    int
	}
	memo := make(map[key]float64, 64)
	return func(term string, n int) float64 {
		if n < 1 || n > 3 {
			return 0
		}
		k := key{term: term, n: n}
		if v, ok := memo[k]; ok {
			return v
		}
		tfr, err := reader.TermFieldReader(ctx, []byte(term), fields[n], false, false, false)
		if err != nil {
			memo[k] = 0
			return 0
		}
		df := tfr.Count()
		_ = tfr.Close()
		v := math.Log(1 + float64(total)/(float64(df)+1))
		memo[k] = v
		return v
	}
}

// loadDoc reads the CAS subtitle object, caching the parsed doc in redis-cache.
func (s *Service) loadDoc(ctx context.Context, videoID uint64, track, hashHex string) (Doc, error) {
	key := fmt.Sprintf("upseek:subdoc:%d:%s", videoID, track)
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var d Doc
			if json.Unmarshal(raw, &d) == nil && (d.Hash == "" || d.Hash == hashHex) {
				return d, nil
			}
		}
	}
	raw, err := s.blob.GetBytes(ctx, blob.CASKey(hashHex))
	if err != nil {
		return Doc{}, err
	}
	var segs []subtitle.Segment
	if err := json.Unmarshal(raw, &segs); err != nil {
		return Doc{}, err
	}
	d := BuildDoc(videoID, track, segs)
	d.Hash = hashHex
	if s.cache != nil {
		if enc, err := json.Marshal(d); err == nil {
			_ = s.cache.Set(ctx, key, enc, 24*time.Hour).Err()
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

// snippetWindow returns up to 80 runes of context on each side of the hit and
// the highlight offsets inside the result (§5.1 step 6).
func snippetWindow(doc Doc, fromSeg, toSeg int) (string, int, int) {
	if fromSeg < 0 || fromSeg >= len(doc.Segments) {
		return "", 0, 0
	}
	if toSeg >= len(doc.Segments) {
		toSeg = len(doc.Segments) - 1
	}

	before := ""
	for i := fromSeg - 1; i >= 0; i-- {
		before = strings.TrimSpace(doc.Segments[i].Text + " " + before)
		if r := []rune(before); len(r) > snippetRunes {
			before = string(r[len(r)-snippetRunes:])
			break
		}
	}
	parts := make([]string, 0, toSeg-fromSeg+1)
	for i := fromSeg; i <= toSeg; i++ {
		parts = append(parts, doc.Segments[i].Text)
	}
	hit := strings.Join(parts, " ")

	after := ""
	for i := toSeg + 1; i < len(doc.Segments); i++ {
		after = strings.TrimSpace(after + " " + doc.Segments[i].Text)
		if r := []rune(after); len(r) >= snippetRunes {
			after = string(r[:snippetRunes])
			break
		}
	}

	out := before
	if out != "" {
		out += " "
	}
	hlStart := len([]rune(out))
	out += hit
	hlEnd := hlStart + len([]rune(hit))
	if after != "" {
		out += " " + after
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
