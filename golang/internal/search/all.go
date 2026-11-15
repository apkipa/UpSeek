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

	"upseek/internal/cas"
	"upseek/internal/db"
	"upseek/internal/extractor"
)

const (
	KindCreator = "creator"
	KindVideo   = "video"

	creatorMixedFloor = 0.50
	creatorMultExact  = 1.40
	creatorMultPrefix = 1.25
	creatorMultSub    = 1.05

	weightID          = 1.50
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
	AvatarHash  string `json:"avatar_hash"`
	SpaceURL    string `json:"space_url"`
	VideoCount  int    `json:"video_count"`
}

type AllVideoItem struct {
	VideoItemID uint64    `json:"video_item_id"`
	CreatorID   uint64    `json:"creator_id"`
	CreatorName string    `json:"creator_name"`
	Platform    string    `json:"platform"`
	IngestMode  string    `json:"ingest_mode"`
	Title       string    `json:"title"`
	PartTitle   string    `json:"part_title"`
	CoverHash   string    `json:"cover_hash"`
	DurationSec uint32    `json:"duration_sec"`
	PubTime     *string   `json:"pub_time,omitempty"`
	SourceURL   string    `json:"source_url"`
	MediaStatus string    `json:"media_status"`
	MatchedMeta bool      `json:"matched_meta"`
	HitCount    int       `json:"hit_count"`
	Hits        []HitView `json:"hits,omitempty"`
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
// of query coverage R_q and entity rune specificity P_e (preventing generic
// short words from inflating long channel names), tier is 3=exact, 2=prefix,
// 1=substring/partial, 0=none, and mixedScore is >0 only when raw >= 0.50.
func ScoreCreatorMatch(terms []string, rawQuery, name, uid string, idf IDFFunc) (raw float64, tier int, mixedScore float64) {
	normQuery := Normalize(rawQuery)
	normName := Normalize(name)
	normUID := Normalize(uid)
	rawLower := strings.ToLower(strings.TrimSpace(rawQuery))
	uidLower := strings.ToLower(strings.TrimSpace(uid))

	sName := entityMatchQuality(terms, normName, idf)
	sUID := entityMatchQuality(terms, normUID, idf)
	raw = math.Max(sName, sUID)

	switch {
	case (normQuery != "" && normName != "" && normName == normQuery) ||
		(uidLower != "" && rawLower == uidLower) ||
		(normQuery != "" && normUID != "" && normUID == normQuery):
		raw = 1.0
		tier = 3
	case (normQuery != "" && normName != "" && strings.HasPrefix(normName, normQuery)) ||
		(rawLower != "" && uidLower != "" && strings.HasPrefix(uidLower, rawLower)):
		if raw <= 0 {
			raw = runeRatioF1(rawLower, uidLower)
		}
		tier = 2
	case (normQuery != "" && normName != "" && strings.Contains(normName, normQuery)) ||
		(rawLower != "" && uidLower != "" && strings.Contains(uidLower, rawLower)):
		if raw <= 0 {
			raw = runeRatioF1(rawLower, uidLower)
		}
		tier = 1
	case raw > 0:
		tier = 1
	default:
		return 0, 0, 0
	}

	if raw >= creatorMixedFloor {
		mult := creatorMultSub
		switch tier {
		case 3:
			mult = creatorMultExact
		case 2:
			mult = creatorMultPrefix
		}
		mixedScore = raw * mult
	}
	return raw, tier, mixedScore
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
	docCovered := make([]bool, len(targetRunes))
	type qPos struct {
		term int
		off  int
	}
	qCovered := make(map[qPos]struct{}, 16)
	for _, f := range frags {
		for k := 0; k < f.Len; k++ {
			if f.Pos+k < len(docCovered) {
				docCovered[f.Pos+k] = true
			}
			qCovered[qPos{term: f.Term, off: f.TermFrom + k}] = struct{}{}
		}
	}
	docCnt := 0
	for _, v := range docCovered {
		if v {
			docCnt++
		}
	}
	matched := docCnt
	if len(qCovered) < matched {
		matched = len(qCovered)
	}
	pe := float64(matched) / float64(len(targetRunes))
	if pe > 1 {
		pe = 1
	}
	if rq+pe <= 0 {
		return 0
	}
	return 2 * rq * pe / (rq + pe)
}

func runeRatioF1(q, target string) float64 {
	qn := float64(len([]rune(q)))
	tn := float64(len([]rune(target)))
	if qn <= 0 || tn <= 0 {
		return 0
	}
	pe := math.Min(1, qn/tn)
	return 2 * pe / (1 + pe)
}

// FuseVideoScore combines a video's intrinsic field scores via DisjunctionMax
// with cross-channel synergy (DESIGN_v2 §5.3). Creator names are intentionally
// excluded so author matches never flood or bias content relevance.
func FuseVideoScore(exactID, exactPage bool, sTitle, sTags, sSub float64, subHitCount int, fallbackMeta bool) float64 {
	cID := 0.0
	if exactID {
		cID = weightID
		if exactPage {
			cID += 0.02
		}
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
	if bestVal <= 0 && fallbackMeta {
		return weightTags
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
	item       CreatorItem
	raw        float64
	tier       int
	mixedScore float64
}

// SearchCreators matches and ranks creators using Normalize + ScoreCreatorMatch,
// shared between GET /api/v1/creators?q=... and POST /api/v1/search/all.
func (s *Service) SearchCreators(ctx context.Context, rawQuery, platform string, page, size int) ([]CreatorItem, int, error) {
	if size < 1 || size > 100 {
		size = 20
	}
	terms := SplitTerms(rawQuery)
	if len(terms) == 0 && strings.TrimSpace(rawQuery) == "" {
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

	ranked, err := s.rankCreators(ctx, terms, rawQuery, platform, idf)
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

func (s *Service) rankCreators(ctx context.Context, terms []string, rawQuery, platform string, idf IDFFunc) ([]rankedCreator, error) {
	where := ""
	var args []any
	if p := strings.TrimSpace(platform); p != "" {
		where = " WHERE c.platform = ?"
		args = append(args, p)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_hash, c.space_url, COUNT(v.id) "+
			"FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id"+where+
			" GROUP BY c.id",
		args...)
	if err != nil {
		return nil, fmt.Errorf("query creators: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var matched []rankedCreator
	for rows.Next() {
		var (
			c          CreatorItem
			avatarHash []byte
		)
		if err := rows.Scan(&c.ID, &c.Platform, &c.PlatformUID, &c.Name, &avatarHash, &c.SpaceURL, &c.VideoCount); err != nil {
			return nil, fmt.Errorf("scan creator: %w", err)
		}
		c.AvatarHash = cas.EncodeHex(avatarHash)
		raw, tier, mixed := ScoreCreatorMatch(terms, rawQuery, c.Name, c.PlatformUID, idf)
		if tier == 0 {
			continue
		}
		matched = append(matched, rankedCreator{
			item:       c,
			raw:        raw,
			tier:       tier,
			mixedScore: mixed,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate creators: %w", err)
	}

	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.tier != b.tier {
			return a.tier > b.tier
		}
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
		"upseek:search:all:%d:%d:%s:%s",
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
	qPageURL string,
	idf IDFFunc,
) (exactID, exactPage bool, sTitle, sTags float64) {
	exactID, exactPage = matchVideoIDHints(s.extractors, row.SourceURL, qTokens, qPageURL)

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

	if len(row.Tags) > 0 {
		normTags := make([]string, 0, len(row.Tags))
		for _, tg := range row.Tags {
			if nt := Normalize(tg); nt != "" {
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
	}
	return exactID, exactPage, sTitle, sTags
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
	qTokens, qPageURL := extractQueryIDHints(s.extractors, rawQuery)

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
		exactID, exactPage, sTitle, sTags := s.scoreMetaChannels(c, terms, metaTerms, hasExtraMetaTerms, qTokens, qPageURL, idf)
		ranked[i] = scored{
			id:    c.ID,
			score: FuseVideoScore(exactID, exactPage, sTitle, sTags, 0, 0, true),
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
		creators, cerr := s.rankCreators(ctx, terms, rawQuery, f.Platform, idf)
		if cerr != nil {
			return cachedAllPayload{}, cerr
		}
		counts.Creators = len(creators)
		for _, rc := range creators {
			if rc.mixedScore > 0 {
				entries = append(entries, cachedAllEntry{
					Kind:  KindCreator,
					ID:    rc.item.ID,
					Score: rc.mixedScore,
				})
			}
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
		qTokens, qPageURL := extractQueryIDHints(s.extractors, rawQuery)
		for _, id := range candIDs {
			row, ok := rows[id]
			if !ok {
				continue
			}
			exactID, exactPage, sTitle, sTags := s.scoreMetaChannels(
				row, terms, metaTerms, hasExtraMetaTerms, qTokens, qPageURL, idf,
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

			score := FuseVideoScore(exactID, exactPage, sTitle, sTags, sSub, hitCount, metaSet[id])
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

func extractQueryIDHints(reg *extractor.Registry, rawQuery string) (map[string]bool, string) {
	tokens := make(map[string]bool)
	var pageURL string
	for _, field := range strings.Fields(rawQuery) {
		if reg != nil && extractor.IsHTTPURL(field) {
			if ext := reg.For(field); ext != nil {
				if ids, err := ext.Analyze(field); err == nil && ids.PageNo > 1 && ids.CanonicalURL != "" {
					pageURL = Normalize(ids.CanonicalURL)
				}
			}
			for _, tok := range reg.SearchTokens(field) {
				if nt := Normalize(tok); nt != "" {
					tokens[nt] = true
				}
			}
			continue
		}
		if nt := Normalize(field); nt != "" {
			tokens[nt] = true
		}
	}
	return tokens, pageURL
}

func matchVideoIDHints(reg *extractor.Registry, sourceURL string, qTokens map[string]bool, qPageURL string) (exactID, exactPage bool) {
	if sourceURL == "" {
		return false, false
	}
	normSrc := Normalize(sourceURL)
	if qPageURL != "" && normSrc == qPageURL {
		return true, true
	}
	if reg == nil {
		return false, false
	}
	for _, tok := range reg.SearchTokens(sourceURL) {
		if nt := Normalize(tok); nt != "" && qTokens[nt] {
			return true, false
		}
	}
	return false, false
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

	creatorMap := make(map[uint64]CreatorItem, len(creatorIDs))
	if len(creatorIDs) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(creatorIDs)), ",")
		args := make([]any, 0, len(creatorIDs))
		for _, id := range creatorIDs {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx,
			"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_hash, c.space_url, COUNT(v.id) "+
				"FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id "+
				"WHERE c.id IN ("+ph+") GROUP BY c.id",
			args...)
		if err != nil {
			return nil, fmt.Errorf("hydrate creators: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				c          CreatorItem
				avatarHash []byte
			)
			if err := rows.Scan(&c.ID, &c.Platform, &c.PlatformUID, &c.Name, &avatarHash, &c.SpaceURL, &c.VideoCount); err != nil {
				return nil, fmt.Errorf("scan hydrated creator: %w", err)
			}
			c.AvatarHash = cas.EncodeHex(avatarHash)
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
				"v.title, v.part_title, v.cover_hash, v.duration_sec, "+
				"DATE_FORMAT(v.pub_time, '%Y-%m-%dT%H:%i:%sZ'), v.source_url, v.media_status"+
				db.VideoJoinLeft+" WHERE v.id IN ("+ph+")",
			args...)
		if err != nil {
			return nil, fmt.Errorf("hydrate videos: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				v         AllVideoItem
				coverHash []byte
				pubTime   *string
			)
			if err := rows.Scan(
				&v.VideoItemID, &v.CreatorID, &v.CreatorName, &v.Platform, &v.IngestMode,
				&v.Title, &v.PartTitle, &coverHash, &v.DurationSec, &pubTime, &v.SourceURL, &v.MediaStatus,
			); err != nil {
				return nil, fmt.Errorf("scan hydrated video: %w", err)
			}
			v.CoverHash = cas.EncodeHex(coverHash)
			if pubTime != nil && *pubTime != "" {
				v.PubTime = pubTime
			}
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
