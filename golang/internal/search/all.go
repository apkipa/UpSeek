package search

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/providers"
)

const (
	KindCreator = "creator"
	KindVideo   = "video"

	weightID          = 1.50
	weightCreator     = 1.40
	weightTitle       = 1.15
	weightSubtitle    = 1.00
	weightTags        = 0.85
	synergyTieBreaker = 0.20
	maxDensityBonus   = 0.06
	densityScale      = 0.02
	maxAllVideoHits   = 3
)

type AllRequest struct {
	Query   string  `json:"query"`
	Filters Filters `json:"filters"`
	Page    int     `json:"page"`
}

type AllCounts struct {
	Videos    int `json:"videos"`
	Subtitles int `json:"subtitles"`
	Creators  int `json:"creators"`
}

type CreatorItem struct {
	ID          uint64 `json:"id"`
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid"`
	Name        string `json:"name"`
	AvatarURL   string `json:"avatar_url"`
	SpaceURL    string `json:"space_url"`
	VideoCount  int    `json:"video_count"`
}

type AllVideoItem struct {
	VideoItemID   uint64    `json:"video_item_id"`
	CreatorID     uint64    `json:"creator_id"`
	CreatorName   string    `json:"creator_name"`
	Platform      string    `json:"platform"`
	IngestMode    string    `json:"ingest_mode"`
	Title         string    `json:"title"`
	PartTitle     string    `json:"part_title"`
	CoverURL      string    `json:"cover_url"`
	DurationSec   uint32    `json:"duration_sec"`
	PubTime       *string   `json:"pub_time,omitempty"`
	SourceURL     string    `json:"source_url"`
	MediaStatus   string    `json:"media_status"`
	CCStatus      string    `json:"cc_status"`
	ASRStatus     string    `json:"asr_status"`
	VisualStatus  string    `json:"visual_status"`
	VisualState   string    `json:"visual_state"`
	SummaryStatus string    `json:"summary_status"`
	NormVersion   uint32    `json:"norm_version"`
	TaskStatus    string    `json:"task_status"`
	MatchedMeta   bool      `json:"matched_meta"`
	HitCount      int       `json:"hit_count"`
	Hits          []HitView `json:"hits,omitempty"`
}

type AllItem struct {
	Kind    string        `json:"kind"`
	Score   float64       `json:"score"`
	Creator *CreatorItem  `json:"creator,omitempty"`
	Video   *AllVideoItem `json:"video,omitempty"`
}

type AllResult struct {
	Items  []AllItem `json:"items"`
	Total  int       `json:"total"`
	Counts AllCounts `json:"counts"`
	Page   int       `json:"page"`
	Size   int       `json:"size"`
}

type cachedAllEntry struct {
	Kind        string    `json:"k"`
	ID          uint64    `json:"id"`
	Score       float64   `json:"s"`
	MatchedMeta bool      `json:"mm,omitempty"`
	HitCount    int       `json:"hc,omitempty"`
	Hits        []HitView `json:"h,omitempty"`
}

type cachedAllPayload struct {
	Entries []cachedAllEntry `json:"entries"`
	Counts  AllCounts        `json:"counts"`
}

// ScoreCreatorMatch evaluates a creator's own name and platform_uid against the
// query without leaking video attributes. raw in [0, 1] is the F1 harmonic mean
// of query coverage R_q and unweighted entity rune specificity P_e; score
// scales raw by weightCreator (1.40) without tier jumps, prefix bias, script
// character weights, or hard drop cutoffs.
func ScoreCreatorMatch(terms []string, name, uid string, idf IDFFunc) (raw float64, score float64) {
	sName := entityMatchQuality(terms, Normalize(name), idf)
	sUID := entityMatchQuality(terms, Normalize(uid), idf)
	raw = math.Max(sName, sUID)
	return raw, weightCreator * raw
}

func entityMatchQuality(terms []string, normTarget string, idf IDFFunc) float64 {
	rq := ScoreField(terms, normTarget, idf)
	if rq <= 0 || normTarget == "" {
		return 0
	}
	targetRunes := []rune(normTarget)
	frags := FindFragments(terms, normTarget, idf)
	if len(frags) == 0 {
		return 0
	}
	targetLen := 0
	for _, r := range targetRunes {
		if r != ' ' {
			targetLen++
		}
	}
	if targetLen == 0 {
		return 0
	}

	docCovered := make([]bool, len(targetRunes))
	type qPos struct {
		term int
		off  int
	}
	qCovered := make(map[qPos]struct{}, 16)
	for _, f := range frags {
		for k := 0; k < f.Len; k++ {
			if f.Pos+k < len(docCovered) && targetRunes[f.Pos+k] != ' ' {
				docCovered[f.Pos+k] = true
				qCovered[qPos{term: f.Term, off: f.TermFrom + k}] = struct{}{}
			}
		}
	}
	docCnt := 0
	for _, v := range docCovered {
		if v {
			docCnt++
		}
	}
	matched := min(docCnt, len(qCovered))
	pe := math.Min(1, float64(matched)/float64(targetLen))
	if rq+pe <= 0 {
		return 0
	}
	return 2 * rq * pe / (rq + pe)
}

// FuseVideoScore combines a video's intrinsic field scores via DisjunctionMax
// with cross-channel synergy (DESIGN_v2 §5.3). Creator names are intentionally
// excluded so author matches never flood or bias content relevance.
func FuseVideoScore(exactID bool, sTitle, sTags, sSub float64, subHitCount int) float64 {
	cID := 0.0
	if exactID {
		cID = weightID
	}
	cTitle := weightTitle * sTitle
	cSub := 0.0
	if sSub > 0 {
		bonus := 0.0
		if subHitCount > 1 {
			bonus = math.Min(maxDensityBonus, densityScale*math.Log(float64(subHitCount)))
		}
		cSub = weightSubtitle * (sSub + bonus)
	}
	cTags := weightTags * sTags

	channels := [4]float64{cID, cTitle, cSub, cTags}
	bestIdx := 0
	bestVal := channels[0]
	for i := 1; i < len(channels); i++ {
		if channels[i] > bestVal {
			bestVal = channels[i]
			bestIdx = i
		}
	}
	if bestVal <= 0 {
		return 0
	}
	other := 0.0
	for i, v := range channels {
		if i != bestIdx {
			other += v
		}
	}
	return bestVal + synergyTieBreaker*other
}

type rankedCreator struct {
	item  CreatorItem
	raw   float64
	score float64
}

// SearchCreators matches and ranks creators using Normalize + ScoreCreatorMatch,
// shared between GET /api/v1/creators?q=... and POST /api/v1/search/all.
func (s *Service) SearchCreators(ctx context.Context, rawQuery, platform string, page, size int) ([]CreatorItem, int, error) {
	if size < 1 || size > 100 {
		size = 20
	}
	terms := SplitTerms(rawQuery)
	if len(terms) == 0 {
		return []CreatorItem{}, 0, nil
	}

	var readerCloser func()
	idf := IDFFunc(func(string, int) float64 { return 1 })
	if s.idx != nil {
		if reader, err := s.newReader(); err == nil {
			readerCloser = func() { _ = reader.Close() }
			idf = s.idfFunc(ctx, reader)
		}
	}
	if readerCloser != nil {
		defer readerCloser()
	}

	ranked, err := s.rankCreators(ctx, terms, platform, idf)
	if err != nil {
		return nil, 0, err
	}
	total := len(ranked)
	maxPage := 1
	if total > 0 {
		maxPage = (total + size - 1) / size
	}
	if page < 1 {
		page = 1
	}
	if page > maxPage {
		page = maxPage
	}
	offset := (page - 1) * size
	if offset >= total {
		return []CreatorItem{}, total, nil
	}
	end := offset + size
	if end > total {
		end = total
	}
	out := make([]CreatorItem, 0, end-offset)
	for _, rc := range ranked[offset:end] {
		out = append(out, rc.item)
	}
	return out, total, nil
}

func (s *Service) rankCreators(ctx context.Context, terms []string, platform string, idf IDFFunc) ([]rankedCreator, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	where := ""
	var args []any
	if p := strings.TrimSpace(platform); p != "" {
		where = " WHERE c.platform = ?"
		args = append(args, p)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url "+
			"FROM creator c"+where,
		args...)
	if err != nil {
		return nil, fmt.Errorf("query creators: %w", err)
	}
	defer func() { _ = rows.Close() }()

	now := time.Now()
	var matched []rankedCreator
	for rows.Next() {
		var (
			c         CreatorItem
			avatarKey string
		)
		if err := rows.Scan(&c.ID, &c.Platform, &c.PlatformUID, &c.Name, &avatarKey, &c.SpaceURL); err != nil {
			return nil, fmt.Errorf("scan creator: %w", err)
		}
		c.AvatarURL = s.presignGet(avatarKey, now)
		raw, score := ScoreCreatorMatch(terms, c.Name, c.PlatformUID, idf)
		if score <= 0 {
			continue
		}
		matched = append(matched, rankedCreator{
			item:  c,
			raw:   raw,
			score: score,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate creators: %w", err)
	}
	if len(matched) == 0 {
		return nil, nil
	}

	ph := strings.TrimSuffix(strings.Repeat("?,", len(matched)), ",")
	countArgs := make([]any, len(matched))
	for i, m := range matched {
		countArgs[i] = m.item.ID
	}
	countRows, err := s.db.QueryContext(ctx,
		"SELECT creator_id, COUNT(*) FROM video_item WHERE creator_id IN ("+ph+") GROUP BY creator_id",
		countArgs...)
	if err != nil {
		return nil, fmt.Errorf("count creator videos: %w", err)
	}
	defer func() { _ = countRows.Close() }()
	counts := make(map[uint64]int, len(matched))
	for countRows.Next() {
		var cid uint64
		var cnt int
		if err := countRows.Scan(&cid, &cnt); err != nil {
			return nil, fmt.Errorf("scan creator video count: %w", err)
		}
		counts[cid] = cnt
	}
	if err := countRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate creator video counts: %w", err)
	}
	for i := range matched {
		matched[i].item.VideoCount = counts[matched[i].item.ID]
	}

	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if math.Abs(a.raw-b.raw) > 1e-9 {
			return a.raw > b.raw
		}
		if a.item.VideoCount != b.item.VideoCount {
			return a.item.VideoCount > b.item.VideoCount
		}
		return a.item.ID > b.item.ID
	})
	return matched, nil
}

// QueryAll executes heterogeneous CPU-only search across creators, video
// metadata, and subtitles, caching the ranked stream for 5m (DESIGN_v2 §5.3).
func (s *Service) QueryAll(ctx context.Context, req AllRequest) (AllResult, error) {
	if req.Page < 1 {
		req.Page = 1
	}
	rawQuery := strings.TrimSpace(req.Query)
	terms := SplitTerms(rawQuery)
	metaTerms := s.SplitMetaTerms(rawQuery)
	if len(terms) == 0 && len(metaTerms) == 0 {
		return AllResult{Items: []AllItem{}, Page: req.Page, Size: VideosPerPage}, nil
	}

	f := req.Filters
	f.Track = ""
	payload, err := s.allPayload(ctx, rawQuery, terms, metaTerms, f)
	if err != nil {
		return AllResult{}, err
	}
	start, end := pageBounds(len(payload.Entries), req.Page)
	items, err := s.hydrateAllEntries(ctx, payload.Entries[start:end])
	if err != nil {
		return AllResult{}, err
	}
	return AllResult{
		Items:  items,
		Total:  len(payload.Entries),
		Counts: payload.Counts,
		Page:   req.Page,
		Size:   VideosPerPage,
	}, nil
}

func (s *Service) allCacheKey(ctx context.Context, rawQuery string, f Filters) string {
	qsum := sha256.Sum256([]byte(rawQuery))
	fraw, _ := json.Marshal(f)
	fsum := sha256.Sum256(fraw)
	return fmt.Sprintf(
		"upseek:search:all:v4:%d:%d:%s:%s",
		s.candidateDocs(ctx),
		s.maxHits(ctx),
		hex.EncodeToString(qsum[:]),
		hex.EncodeToString(fsum[:]),
	)
}

func (s *Service) allPayload(ctx context.Context, rawQuery string, terms, metaTerms []string, f Filters) (cachedAllPayload, error) {
	key := s.allCacheKey(ctx, rawQuery, f)
	if s.cache != nil {
		if raw, err := s.cache.Get(ctx, key).Bytes(); err == nil {
			var cached cachedAllPayload
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}

	payload, err := s.computeAll(ctx, rawQuery, terms, metaTerms, f)
	if err != nil {
		return cachedAllPayload{}, err
	}
	if s.cache != nil {
		if raw, err := json.Marshal(payload); err == nil {
			_ = s.cache.Set(ctx, key, raw, searchCacheTTL).Err()
		}
	}
	return payload, nil
}

// MetaCandidate carries the intrinsic video metadata fields scored by both
// QueryAll and GET /api/v1/videos?q=... relevance ranking (DESIGN_v2 §5.3).
type MetaCandidate struct {
	ID        uint64
	Title     string
	PartTitle string
	Tags      []string
	SourceURL string
}

type metaScoringRow = MetaCandidate

func (s *Service) scoreMetaChannels(
	row MetaCandidate,
	terms, metaTerms []string,
	hasExtraMetaTerms bool,
	qTokens map[string]bool,
	idf IDFFunc,
) (exactID bool, sTitle, sTags float64) {
	exactID = matchVideoID(s.extractors, row.SourceURL, qTokens)

	normTitle := Normalize(row.Title)
	normPart := Normalize(row.PartTitle)
	sTitle = math.Max(
		ScoreField(terms, normTitle, idf),
		ScoreField(terms, normPart, idf),
	)
	if hasExtraMetaTerms {
		sTitle = math.Max(sTitle, math.Max(
			ScoreField(metaTerms, normTitle, idf),
			ScoreField(metaTerms, normPart, idf),
		))
	}

	normTags := make([]string, 0, len(row.Tags)+1)
	for _, tg := range row.Tags {
		if nt := Normalize(tg); nt != "" {
			normTags = append(normTags, nt)
		}
	}
	if row.SourceURL != "" && (s.extractors == nil || len(s.extractors.SearchTokens(row.SourceURL)) == 0) {
		if nt := Normalize(row.SourceURL); nt != "" {
			normTags = append(normTags, nt)
		}
	}
	if len(normTags) > 0 {
		joined := strings.Join(normTags, "\x00")
		sTags = ScoreField(terms, joined, idf)
		if hasExtraMetaTerms {
			sTags = math.Max(sTags, ScoreField(metaTerms, joined, idf))
		}
	}
	return exactID, sTitle, sTags
}

// RankMetaCandidates orders matched catalog videos by FuseVideoScore's intrinsic
// metadata channels (C_id, C_title, C_tags), breaking ties by ID descending.
func (s *Service) RankMetaCandidates(ctx context.Context, rawQuery string, candidates []MetaCandidate) []uint64 {
	if len(candidates) == 0 {
		return nil
	}
	rawQuery = strings.TrimSpace(rawQuery)
	terms := SplitTerms(rawQuery)
	metaTerms := s.SplitMetaTerms(rawQuery)
	hasExtraMetaTerms := len(metaTerms) > 0 && !slices.Equal(terms, metaTerms)
	qTokens := extractQueryIDTokens(s.extractors, rawQuery)

	idf := s.idfFunc(ctx, nil)
	if s.idx != nil {
		if r, err := s.newReader(); err == nil {
			defer func() { _ = r.Close() }()
			idf = s.idfFunc(ctx, r)
		}
	}

	type scored struct {
		id    uint64
		score float64
	}
	ranked := make([]scored, len(candidates))
	for i, c := range candidates {
		exactID, sTitle, sTags := s.scoreMetaChannels(c, terms, metaTerms, hasExtraMetaTerms, qTokens, idf)
		ranked[i] = scored{
			id:    c.ID,
			score: FuseVideoScore(exactID, sTitle, sTags, 0, 0),
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if math.Abs(ranked[i].score-ranked[j].score) > 1e-9 {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].id > ranked[j].id
	})
	out := make([]uint64, len(ranked))
	for i, r := range ranked {
		out[i] = r.id
	}
	return out
}

func (s *Service) computeAll(ctx context.Context, rawQuery string, terms, metaTerms []string, f Filters) (cachedAllPayload, error) {
	reader, err := s.newReader()
	if err != nil {
		return cachedAllPayload{}, err
	}
	defer func() { _ = reader.Close() }()
	idf := s.idfFunc(ctx, reader)

	var (
		counts  AllCounts
		entries []cachedAllEntry
	)

	if f.CreatorID == nil && f.VideoItemID == nil {
		creators, cerr := s.rankCreators(ctx, terms, f.Platform, idf)
		if cerr != nil {
			return cachedAllPayload{}, cerr
		}
		counts.Creators = len(creators)
		for _, rc := range creators {
			entries = append(entries, cachedAllEntry{
				Kind:  KindCreator,
				ID:    rc.item.ID,
				Score: rc.score,
			})
		}
	}

	var subGroups []subtitleGroup
	if len(terms) > 0 {
		sg, serr := s.groups(ctx, terms, f)
		if serr != nil {
			return cachedAllPayload{}, serr
		}
		subGroups = sg
	}
	counts.Subtitles = len(subGroups)

	var metaIDs []uint64
	if len(metaTerms) > 0 {
		mids, merr := s.RecallMetaFiltered(ctx, metaTerms, f)
		if merr != nil {
			return cachedAllPayload{}, merr
		}
		if f.VideoItemID != nil {
			filtered := mids[:0]
			for _, id := range mids {
				if id == *f.VideoItemID {
					filtered = append(filtered, id)
				}
			}
			mids = filtered
		}
		metaIDs = mids
	}

	metaSet := make(map[uint64]bool, len(metaIDs))
	candIDs := make([]uint64, 0, len(metaIDs)+len(subGroups))
	seenCand := make(map[uint64]bool, len(metaIDs)+len(subGroups))
	for _, id := range metaIDs {
		metaSet[id] = true
		if !seenCand[id] {
			seenCand[id] = true
			candIDs = append(candIDs, id)
		}
	}
	subByVideo := make(map[uint64]subtitleGroup, len(subGroups))
	for _, g := range subGroups {
		subByVideo[g.VideoItemID] = g
		if !seenCand[g.VideoItemID] {
			seenCand[g.VideoItemID] = true
			candIDs = append(candIDs, g.VideoItemID)
		}
	}

	if len(candIDs) > 0 {
		rows, lerr := loadMetaScoringRows(ctx, s.db, candIDs, f)
		if lerr != nil {
			return cachedAllPayload{}, lerr
		}
		for id := range metaSet {
			if _, ok := rows[id]; ok {
				counts.Videos++
			}
		}

		hasExtraMetaTerms := len(metaTerms) > 0 && !slices.Equal(terms, metaTerms)
		qTokens := extractQueryIDTokens(s.extractors, rawQuery)
		for _, id := range candIDs {
			row, ok := rows[id]
			if !ok {
				continue
			}
			exactID, sTitle, sTags := s.scoreMetaChannels(
				row, terms, metaTerms, hasExtraMetaTerms, qTokens, idf,
			)

			var (
				sSub     float64
				hitCount int
				topHits  []HitView
			)
			if sg, ok := subByVideo[id]; ok {
				sSub = sg.Score
				hitCount = len(sg.Hits)
				limit := len(sg.Hits)
				if limit > maxAllVideoHits {
					limit = maxAllVideoHits
				}
				topHits = make([]HitView, limit)
				copy(topHits, sg.Hits[:limit])
			}

			score := FuseVideoScore(exactID, sTitle, sTags, sSub, hitCount)
			if score <= 0 {
				continue
			}
			entries = append(entries, cachedAllEntry{
				Kind:        KindVideo,
				ID:          id,
				Score:       score,
				MatchedMeta: metaSet[id],
				HitCount:    hitCount,
				Hits:        topHits,
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if math.Abs(a.Score-b.Score) > 1e-9 {
			return a.Score > b.Score
		}
		if a.Kind != b.Kind {
			return a.Kind == KindCreator
		}
		return a.ID > b.ID
	})
	if len(entries) > maxVideos {
		entries = entries[:maxVideos]
	}

	return cachedAllPayload{
		Entries: entries,
		Counts:  counts,
	}, nil
}

func extractQueryIDTokens(reg *extractor.Registry, rawQuery string) map[string]bool {
	tokens := make(map[string]bool)
	for _, field := range strings.Fields(rawQuery) {
		if reg != nil && extractor.IsHTTPURL(field) {
			if extTokens := reg.SearchTokens(field); len(extTokens) > 0 {
				if nt := Normalize(extTokens[0]); nt != "" {
					tokens[nt] = true
				}
				continue
			}
		}
		if nt := Normalize(field); nt != "" {
			tokens[nt] = true
		}
	}
	return tokens
}

func matchVideoID(reg *extractor.Registry, sourceURL string, qTokens map[string]bool) bool {
	if sourceURL == "" || len(qTokens) == 0 {
		return false
	}
	if reg != nil {
		if extTokens := reg.SearchTokens(sourceURL); len(extTokens) > 0 {
			for _, tok := range extTokens {
				if nt := Normalize(tok); nt != "" && qTokens[nt] {
					return true
				}
			}
			return false
		}
	}
	normSrc := Normalize(sourceURL)
	return normSrc != "" && qTokens[normSrc]
}

func loadMetaScoringRows(ctx context.Context, database *db.DB, ids []uint64, f Filters) (map[uint64]metaScoringRow, error) {
	out := make(map[uint64]metaScoringRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+4)
	for _, id := range ids {
		args = append(args, id)
	}
	sqlText := "SELECT v.id, v.title, v.part_title, v.tags_json, v.source_url" +
		db.VideoJoinLeft + " WHERE v.id IN (" + placeholders + ")"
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
	rows, err := database.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("load meta scoring rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			r        metaScoringRow
			tagsJSON []byte
		)
		if err := rows.Scan(&r.ID, &r.Title, &r.PartTitle, &tagsJSON, &r.SourceURL); err != nil {
			return nil, fmt.Errorf("scan meta scoring row: %w", err)
		}
		if len(tagsJSON) > 0 {
			_ = json.Unmarshal(tagsJSON, &r.Tags)
		}
		out[r.ID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate meta scoring rows: %w", err)
	}
	return out, nil
}

func (s *Service) hydrateAllEntries(ctx context.Context, entries []cachedAllEntry) ([]AllItem, error) {
	if len(entries) == 0 {
		return []AllItem{}, nil
	}
	var (
		creatorIDs []uint64
		videoIDs   []uint64
	)
	for _, e := range entries {
		switch e.Kind {
		case KindCreator:
			creatorIDs = append(creatorIDs, e.ID)
		case KindVideo:
			videoIDs = append(videoIDs, e.ID)
		}
	}

	now := time.Now()
	creatorMap := make(map[uint64]CreatorItem, len(creatorIDs))
	if len(creatorIDs) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(creatorIDs)), ",")
		args := make([]any, 0, len(creatorIDs))
		for _, id := range creatorIDs {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx,
			"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, COUNT(v.id) "+
				"FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id "+
				"WHERE c.id IN ("+ph+") GROUP BY c.id",
			args...)
		if err != nil {
			return nil, fmt.Errorf("hydrate creators: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				c         CreatorItem
				avatarKey string
			)
			if err := rows.Scan(&c.ID, &c.Platform, &c.PlatformUID, &c.Name, &avatarKey, &c.SpaceURL, &c.VideoCount); err != nil {
				return nil, fmt.Errorf("scan hydrated creator: %w", err)
			}
			c.AvatarURL = s.presignGet(avatarKey, now)
			creatorMap[c.ID] = c
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate hydrated creators: %w", err)
		}
	}

	videoMap := make(map[uint64]AllVideoItem, len(videoIDs))
	if len(videoIDs) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(videoIDs)), ",")
		args := make([]any, 0, len(videoIDs))
		for _, id := range videoIDs {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx,
			"SELECT v.id, v.creator_id, COALESCE(c.name, ''), COALESCE(c.platform, 'other'), v.ingest_mode, "+
				"v.title, v.part_title, v.cover_key, v.duration_sec, "+
				"DATE_FORMAT(v.pub_time, '%Y-%m-%dT%H:%i:%sZ'), v.source_url, "+
				"v.media_status, v.cc_status, v.asr_status, v.visual_status, v.summary_status, "+
				"v.norm_version, v.visual_model, "+db.LatestTaskStatusExpr+
				db.VideoJoinLeft+" WHERE v.id IN ("+ph+")",
			args...)
		if err != nil {
			return nil, fmt.Errorf("hydrate videos: %w", err)
		}
		defer func() { _ = rows.Close() }()
		activeVisual, aerr := providers.LoadVisual(ctx, s.cfg)
		for rows.Next() {
			var (
				v           AllVideoItem
				coverKey    string
				pubTime     *string
				visualModel string
			)
			if err := rows.Scan(
				&v.VideoItemID, &v.CreatorID, &v.CreatorName, &v.Platform, &v.IngestMode,
				&v.Title, &v.PartTitle, &coverKey, &v.DurationSec, &pubTime, &v.SourceURL,
				&v.MediaStatus, &v.CCStatus, &v.ASRStatus, &v.VisualStatus, &v.SummaryStatus,
				&v.NormVersion, &visualModel, &v.TaskStatus,
			); err != nil {
				return nil, fmt.Errorf("scan hydrated video: %w", err)
			}
			v.CoverURL = s.presignGet(coverKey, now)
			if pubTime != nil && *pubTime != "" {
				v.PubTime = pubTime
			}
			v.VisualState = providers.ResolveVisualState(ctx, s.cfg, v.VisualStatus, visualModel, activeVisual.Space, aerr == nil)
			videoMap[v.VideoItemID] = v
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate hydrated videos: %w", err)
		}
	}

	out := make([]AllItem, 0, len(entries))
	for _, e := range entries {
		switch e.Kind {
		case KindCreator:
			c, ok := creatorMap[e.ID]
			if !ok {
				continue
			}
			cp := c
			out = append(out, AllItem{
				Kind:    KindCreator,
				Score:   e.Score,
				Creator: &cp,
			})
		case KindVideo:
			v, ok := videoMap[e.ID]
			if !ok {
				continue
			}
			v.MatchedMeta = e.MatchedMeta
			v.HitCount = e.HitCount
			if len(e.Hits) > 0 {
				hits := make([]HitView, len(e.Hits))
				copy(hits, e.Hits)
				for i := range hits {
					hits[i].JumpURL = s.extractors.RenderURL(v.Platform, v.SourceURL, int(hits[i].StartSec))
				}
				v.Hits = hits
			}
			cp := v
			out = append(out, AllItem{
				Kind:  KindVideo,
				Score: e.Score,
				Video: &cp,
			})
		}
	}
	return out, nil
}
