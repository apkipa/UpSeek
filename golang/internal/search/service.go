package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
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
	CoverKey    string    `json:"cover_key"`
	SourceURL   string    `json:"source_url"`
	MediaVer    *uint64   `json:"media_ver"`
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
	idx   bleve.Index
	db    *db.DB
	blob  *blob.Client
	cache *redis.Client
	cfg   *db.SysConfig
}

func NewService(idx bleve.Index, database *db.DB, bl *blob.Client, cache *redis.Client, cfg *db.SysConfig) *Service {
	return &Service{idx: idx, db: database, blob: bl, cache: cache, cfg: cfg}
}

// maxHits reads search.subtitle.m on each query: the Top-M window applies to
// hits before grouping.
func (s *Service) maxHits(ctx context.Context) int {
	if s.cfg != nil {
		return s.cfg.Int(ctx, "search.subtitle.m", "m", defaultMaxHits)
	}
	return defaultMaxHits
}

type videoRow struct {
	id         uint64
	title      string
	coverKey   string
	creator    string
	platform   string
	externalID string
	pageNo     int
	sourceURL  string
	ccVer      sql.NullInt64
	asrVer     sql.NullInt64
	mediaVer   sql.NullInt64
	visualVer  sql.NullInt64
}

const (
	searchCacheTTL = 5 * time.Minute
	maxVideos      = 1000
	defaultMaxHits = 2000
)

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
	if len(groups) == 0 {
		return []VideoResult{}, nil
	}
	ids := make([]uint64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.VideoItemID)
	}
	videos, err := s.loadVideos(ctx, ids, Filters{})
	if err != nil {
		return nil, err
	}
	items := make([]VideoResult, 0, len(groups))
	for _, g := range groups {
		v, ok := videos[g.VideoItemID]
		if !ok {
			continue
		}
		hits := make([]HitView, len(g.Hits))
		copy(hits, g.Hits)
		for i := range hits {
			hits[i].JumpURL = extractor.RenderURL(v.platform, v.externalID, v.pageNo, v.sourceURL, int(hits[i].StartSec))
		}
		var mediaVer *uint64
		if v.mediaVer.Valid {
			ver := uint64(v.mediaVer.Int64)
			mediaVer = &ver
		}
		items = append(items, VideoResult{
			VideoItemID: g.VideoItemID,
			Title:       v.title,
			CreatorName: v.creator,
			Platform:    v.platform,
			CoverKey:    v.coverKey,
			SourceURL:   v.sourceURL,
			MediaVer:    mediaVer,
			Score:       g.Score,
			Hits:        hits,
		})
	}
	return items, nil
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
	defer reader.Close()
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
		ver := v.ccVer
		if ref.track == "asr" {
			ver = v.asrVer
		}
		if !ver.Valid || ver.Int64 <= 0 {
			continue
		}
		doc, err := s.loadDoc(ctx, ref.videoID, ref.track, ver.Int64)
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
			return err
		}
		if s.cache != nil {
			_ = s.cache.Del(ctx, fmt.Sprintf("upseek:subdoc:%d:%s", videoID, track)).Err()
		}
	}
	return nil
}

// maxMetaIDs bounds one meta recall. A broader query returns a truncated set
// rather than failing; the alternative is scanning video_item, which is what
// the index exists to avoid.
const maxMetaIDs = 20000

// IndexMeta writes the recall-only document for one video. title and partTitle
// are joined with NUL so a phrase can never match across that boundary.
func (s *Service) IndexMeta(videoID uint64, title, partTitle string, m Meta) error {
	text := Normalize(strings.TrimSpace(title))
	if pt := strings.TrimSpace(partTitle); pt != "" {
		text += "\x00" + Normalize(pt)
	}
	return Upsert(s.idx, Doc{VideoItemID: videoID, Track: MetaTrack, NormSeq: text}, m)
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
	track := bleve.NewTermQuery(MetaTrack)
	track.SetField("track")
	req := bleve.NewSearchRequestOptions(bleve.NewConjunctionQuery(append(clause, track)...), maxMetaIDs, 0, false)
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
	track := bleve.NewTermQuery(MetaTrack)
	track.SetField("track")
	res, err := s.idx.SearchInContext(ctx, bleve.NewSearchRequestOptions(track, 0, 0, false))
	if err != nil {
		return 0, err
	}
	if int(res.Total) == rows {
		return 0, nil
	}
	rs, err := s.db.QueryContext(ctx,
		`SELECT v.id, v.title, v.part_title, v.creator_id, COALESCE(c.platform, ''),
		        COALESCE(UNIX_TIMESTAMP(v.pub_time), 0)
		   FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id`)
	if err != nil {
		return 0, err
	}
	defer rs.Close()
	n := 0
	for rs.Next() {
		var (
			id        uint64
			title     string
			partTitle string
			creatorID uint64
			platform  string
			pubTS     int64
		)
		if err := rs.Scan(&id, &title, &partTitle, &creatorID, &platform, &pubTS); err != nil {
			return n, err
		}
		if err := s.IndexMeta(id, title, partTitle, Meta{CreatorID: creatorID, Platform: platform, PubTS: pubTS}); err != nil {
			return n, err
		}
		n++
	}
	return n, rs.Err()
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

	disj := bleve.NewDisjunctionQuery(clause...)
	final := query.Query(disj)
	if m := filterQuery(f); m != nil {
		final = bleve.NewConjunctionQuery(disj, m)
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

func (s *Service) loadVideos(ctx context.Context, ids []uint64, f Filters) (map[uint64]videoRow, error) {
	if len(ids) == 0 {
		return map[uint64]videoRow{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+4)
	for _, id := range ids {
		args = append(args, id)
	}

	sqlText := "SELECT v.id, v.title, v.cover_key, c.name, c.platform, v.external_id, v.page_no, v.source_url, v.cc_ver, v.asr_ver, v.media_ver " +
		"FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id IN (" + placeholders + ")"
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

	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uint64]videoRow, len(ids))
	for rows.Next() {
		var v videoRow
		if err := rows.Scan(&v.id, &v.title, &v.coverKey, &v.creator, &v.platform, &v.externalID, &v.pageNo, &v.sourceURL, &v.ccVer, &v.asrVer, &v.mediaVer); err != nil {
			return nil, err
		}
		out[v.id] = v
	}
	return out, rows.Err()
}

func (s *Service) newReader() (index.IndexReader, error) {
	adv, err := s.idx.Advanced()
	if err != nil {
		return nil, err
	}
	return adv.Reader()
}

func (s *Service) idfFunc(ctx context.Context, reader index.IndexReader) IDFFunc {
	return func(term string, n int) float64 {
		field := fmt.Sprintf("g%d", n)
		tfr, err := reader.TermFieldReader(ctx, []byte(term), field, false, false, false)
		if err != nil {
			return 0
		}
		df := tfr.Count()
		_ = tfr.Close()
		total, _ := reader.DocCount()
		return math.Log(1 + float64(total)/(float64(df)+1))
	}
}

// loadDoc reads the subtitle object, caching the parsed doc in redis-cache.
func (s *Service) loadDoc(ctx context.Context, videoID uint64, track string, ver int64) (Doc, error) {
	key := fmt.Sprintf("upseek:subdoc:%d:%s", videoID, track)
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var d Doc
			if json.Unmarshal(raw, &d) == nil {
				return d, nil
			}
		}
	}
	objKey := fmt.Sprintf("content/%d/%s.%d.json", videoID, track, ver)
	raw, err := s.blob.GetBytes(ctx, s.blob.Perm, objKey)
	if err != nil {
		return Doc{}, err
	}
	var segs []Segment
	if err := json.Unmarshal(raw, &segs); err != nil {
		return Doc{}, err
	}
	d := BuildDoc(videoID, track, segs)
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
