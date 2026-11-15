package search

import (
	"context"
	"math"
	"strings"
	"testing"

	"upseek/internal/extractor"
)

func TestScoreFieldIntactBeatsSplitAndIgnoresProseGapCutoff(t *testing.T) {
	terms := SplitTerms("深度学习")
	sIntact := ScoreField(terms, Normalize("从零掌握深度学习原理"), idfOne)
	if math.Abs(sIntact-1.0) > 1e-9 {
		t.Fatalf("intact ScoreField = %v, want 1.0", sIntact)
	}

	// Intra-term split ("深度" ... "学习") must be penalized by splitAlpha (0.8).
	sSplit := ScoreField(terms, Normalize("深度剖析机器学习"), idfOne)
	if sSplit >= sIntact || sSplit < 0.70 || sSplit > 0.81 {
		t.Fatalf("split ScoreField = %v, want ~0.77 (< intact 1.0)", sSplit)
	}

	// Two terms separated by 30 runes in a structured title must NOT split at
	// ScoreWindows' gapMax=20 prose boundary (which would cap at 0.50).
	filler := strings.Repeat("甲", 30)
	longTitle := Normalize("注意力" + filler + "机制")
	twoTerms := SplitTerms("注意力 机制")
	sLong := ScoreField(twoTerms, longTitle, idfOne)
	if sLong <= 0.65 {
		t.Fatalf("two-term long title ScoreField = %v, want > 0.65 (no gapMax=20 split)", sLong)
	}
}

func TestScoreFieldMultiValueTagsBoundary(t *testing.T) {
	joined := strings.Join([]string{Normalize("计算机视觉"), Normalize("多模态检索")}, "\x00")

	// Cross-boundary bigram "觉多" must NOT match across '\x00'.
	if got := ScoreField(SplitTerms("觉多"), joined, idfOne); got != 0 {
		t.Fatalf("cross-tag boundary matched: %v", got)
	}

	// Matching two distinct tags combines both with multiValueAlpha=0.95 on secondary terms.
	got := ScoreField(SplitTerms("计算机 多模态"), joined, idfOne)
	if got < 0.95 || got > 1.0 {
		t.Fatalf("two-tag match = %v, want ~0.975", got)
	}
}

func TestEmptyIndexIDFFloorRemainsPositive(t *testing.T) {
	idx, err := OpenIndex(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("open empty index: %v", err)
	}
	defer idx.Close()

	svc := NewService(idx, nil, nil, nil, nil, nil)
	reader, err := svc.newReader()
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer reader.Close()

	idf := svc.idfFunc(context.Background(), reader)
	if v := idf("任意", 2); v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		t.Fatalf("empty index idf = %v, want > 0", v)
	}
	if s := ScoreField(SplitTerms("影视飓风"), Normalize("影视飓风"), idf); math.Abs(s-1.0) > 1e-9 {
		t.Fatalf("ScoreField with empty-index IDF = %v, want 1.0", s)
	}
}

func TestHeterogeneousRankingOrderAndCreatorSpecificityGuard(t *testing.T) {
	// 1. Exact ID / ?p=2 URL > Exact BV > Exact Creator > Title+Sub > Title > Prefix Creator > Subtitle > Tags
	sExactPage := FuseVideoScore(true, true, 0, 0, 0, 0, true)
	sExactBV := FuseVideoScore(true, false, 0, 0, 0, 0, true)
	_, tierExact, sCreatorExact := ScoreCreatorMatch(SplitTerms("影视飓风"), "影视飓风", "影视飓风", "946974", idfOne)
	sTitleAndSub := FuseVideoScore(false, false, 1.0, 0, 1.0, 1, true)
	sTitleOnly := FuseVideoScore(false, false, 1.0, 0, 0, 0, true)
	_, tierPrefix, sCreatorPrefix := ScoreCreatorMatch(SplitTerms("影视飓"), "影视飓", "影视飓风", "946974", idfOne)
	sSubDense := FuseVideoScore(false, false, 0, 0, 1.0, 10, false)
	sSubSingle := FuseVideoScore(false, false, 0, 0, 1.0, 1, false)
	sTagsOnly := FuseVideoScore(false, false, 0, 1.0, 0, 0, true)

	if tierExact != 3 || math.Abs(sCreatorExact-1.40) > 1e-9 {
		t.Fatalf("exact creator = (tier=%d, score=%v), want (3, 1.40)", tierExact, sCreatorExact)
	}
	if tierPrefix != 2 {
		t.Fatalf("prefix creator tier = %d, want 2", tierPrefix)
	}

	ladder := []struct {
		name  string
		score float64
	}{
		{"exact_page_url", sExactPage},
		{"exact_bv", sExactBV},
		{"exact_creator", sCreatorExact},
		{"title_plus_sub", sTitleAndSub},
		{"title_only", sTitleOnly},
		{"prefix_creator", sCreatorPrefix},
		{"sub_dense", sSubDense},
		{"sub_single", sSubSingle},
		{"tags_only", sTagsOnly},
	}
	for i := 1; i < len(ladder); i++ {
		if !(ladder[i-1].score > ladder[i].score) {
			t.Fatalf("ranking order violated: %s (%v) <= %s (%v)",
				ladder[i-1].name, ladder[i-1].score, ladder[i].name, ladder[i].score)
		}
	}

	// 2. Generic 2-char topic word inside a long channel name must NOT enter mixed stream,
	//    while still matching in the dedicated Creators tab (tier > 0, raw > 0).
	rawTopic, tierTopic, mixedTopic := ScoreCreatorMatch(
		SplitTerms("科普"), "科普", "硬核科普与前沿人工智能", "123456", idfOne,
	)
	if tierTopic == 0 || rawTopic <= 0 {
		t.Fatalf("expected dedicated creator search to recall substring match, got raw=%v tier=%d", rawTopic, tierTopic)
	}
	if mixedTopic != 0 {
		t.Fatalf("generic topic on long channel name leaked into mixed stream with score=%v", mixedTopic)
	}

	// 3. Repeated single character query "a" on "banana" must not inflate entity coverage.
	_, _, mixedRepeat := ScoreCreatorMatch(SplitTerms("a"), "a", "banana", "999999", idfOne)
	if mixedRepeat != 0 {
		t.Fatalf("repeated single-char query leaked into mixed stream: %v", mixedRepeat)
	}
}

func TestRecallMetaFilteredPushesDownCreatorAndPlatform(t *testing.T) {
	idx, err := OpenIndex(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer idx.Close()

	reg := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
		extractor.NewYouTube("yt-dlp"),
	}, nil)
	svc := NewService(idx, nil, nil, nil, nil, reg)

	if err := svc.IndexMeta(11, "深度学习导论", "", "https://www.bilibili.com/video/BV17x411w7KC", nil, Meta{CreatorID: 1, Platform: "bilibili"}); err != nil {
		t.Fatalf("index 11: %v", err)
	}
	if err := svc.IndexMeta(22, "深度学习实战", "", "https://www.youtube.com/watch?v=jNQXAC9IVRw", nil, Meta{CreatorID: 2, Platform: "youtube"}); err != nil {
		t.Fatalf("index 22: %v", err)
	}

	ctx := context.Background()
	creatorOne := uint64(1)
	ids, err := svc.RecallMetaFiltered(ctx, svc.SplitMetaTerms("深度学习"), Filters{CreatorID: &creatorOne})
	if err != nil {
		t.Fatalf("RecallMetaFiltered by creator: %v", err)
	}
	if len(ids) != 1 || ids[0] != 11 {
		t.Fatalf("RecallMetaFiltered(creator=1) = %v, want [11]", ids)
	}

	idsYT, err := svc.RecallMetaFiltered(ctx, svc.SplitMetaTerms("深度学习"), Filters{Platform: "youtube"})
	if err != nil {
		t.Fatalf("RecallMetaFiltered by platform: %v", err)
	}
	if len(idsYT) != 1 || idsYT[0] != 22 {
		t.Fatalf("RecallMetaFiltered(platform=youtube) = %v, want [22]", idsYT)
	}
}

func TestRankMetaCandidatesOrdersIDTitleTags(t *testing.T) {
	reg := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
	}, nil)
	svc := NewService(nil, nil, nil, nil, nil, reg)

	cands := []MetaCandidate{
		{ID: 300, Title: "随笔漫谈", Tags: []string{"深度学习"}, SourceURL: "https://www.bilibili.com/video/BV17x411w7KC"},
		{ID: 100, Title: "深度学习从入门到精通", Tags: []string{"编程"}, SourceURL: "https://www.bilibili.com/video/BV1xx411c7mD"},
		{ID: 200, Title: "深度剖析机器学习", Tags: nil, SourceURL: "https://www.bilibili.com/video/BV1yy411c7mE"},
	}

	// Intact title match (100) > split title match (200) > tag-only match (300), even though 300 has newest ID.
	got := svc.RankMetaCandidates(context.Background(), "深度学习", cands)
	if len(got) != 3 || got[0] != 100 || got[1] != 200 || got[2] != 300 {
		t.Fatalf("RankMetaCandidates('深度学习') = %v, want [100 200 300]", got)
	}

	// Exact BV lookup elevates video 300 to rank #1.
	gotBV := svc.RankMetaCandidates(context.Background(), "BV17x411w7KC", cands)
	if len(gotBV) != 3 || gotBV[0] != 300 {
		t.Fatalf("RankMetaCandidates('BV17x411w7KC') = %v, want 300 first", gotBV)
	}
}
