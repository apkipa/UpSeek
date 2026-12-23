package search

import (
	"context"
	"strings"
	"testing"

	"upseek/internal/extractor"
	"upseek/internal/subtitle"
)

func TestNormalizeRules(t *testing.T) {
	cases := []struct{ in, want string }{
		{"繁體字", "繁体字"},
		{"Hello，World", "hello world"},
		{"Node.js 教程", "node.js教程"},
		{"3.14", "3.14"},
		{"C++ 与 C#", "c++与c#"},
		{"“引号”", "引号"},
		{"  空白   折叠  ", "空白折叠"},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBuildDocAnchors(t *testing.T) {
	segs := []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Spk: "S01", Text: "你好"},
		{StartMs: 1000, EndMs: 2000, Spk: "S02", Text: "世界"},
		{StartMs: 2000, EndMs: 2500, Spk: "S02", Text: "，"},
	}
	doc := BuildDoc(7, "asr", segs)
	if doc.NormSeq != "你好\x00世界" {
		t.Fatalf("norm seq %q, want speaker boundary '\\x00'", doc.NormSeq)
	}
	if len(doc.Anchors) != 2 {
		t.Fatalf("anchors %d: punctuation-only cue must not anchor", len(doc.Anchors))
	}
	if doc.Anchors[0].SeqStart != 0 || doc.Anchors[0].SeqEnd != 2 {
		t.Fatalf("anchor0 %+v", doc.Anchors[0])
	}
	if doc.Anchors[1].SeqStart != 3 || doc.Anchors[1].SeqEnd != 5 {
		t.Fatalf("anchor1 %+v", doc.Anchors[1])
	}
	if doc.Anchors[1].StartMs != 1000 || doc.Anchors[1].Spk != "S02" {
		t.Fatalf("anchor1 time/spk %+v", doc.Anchors[1])
	}
	if frags := FindFragments(SplitTerms("好世"), doc.NormSeq, idfOne); len(frags) != 0 {
		t.Fatalf("cross-speaker phantom word must not match: %+v", frags)
	}
}

func TestIndexMetaAndRecallByBVAVYouTubeAndTrackingURL(t *testing.T) {
	idx := newMemIndex()
	reg := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
		extractor.NewYouTube("yt-dlp"),
	}, nil)
	svc := NewService(idx, nil, nil, nil, nil, reg)
	ctx := context.Background()

	if err := svc.IndexMeta(ctx, 101, "第一期 访谈", "上篇", "https://www.bilibili.com/video/BV17x411w7KC", []string{"科普"}, Meta{CreatorID: 1, Platform: "bilibili"}); err != nil {
		t.Fatalf("index bili p1: %v", err)
	}
	if err := svc.IndexMeta(ctx, 102, "第一期 访谈", "下篇", "https://www.bilibili.com/video/BV17x411w7KC?p=2", []string{"科普"}, Meta{CreatorID: 1, Platform: "bilibili"}); err != nil {
		t.Fatalf("index bili p2: %v", err)
	}
	if err := svc.IndexMeta(ctx, 201, "Me at the zoo", "", "https://www.youtube.com/watch?v=jNQXAC9IVRw", nil, Meta{CreatorID: 2, Platform: "youtube"}); err != nil {
		t.Fatalf("index yt: %v", err)
	}

	cases := []struct {
		query   string
		wantIDs []uint64
	}{
		{"BV17x411w7KC", []uint64{101, 102}},
		{"bv17x411w7kc", []uint64{101, 102}},
		{"av170001", []uint64{101, 102}},
		{"AV170001", []uint64{101, 102}},
		{"https://www.bilibili.com/video/BV17x411w7KC/?spm_id_from=333.999.0.0&vd_source=deadbeef1234567890", []uint64{101, 102}},
		{"https://www.bilibili.com/video/av170001?spm_id_from=333.999", []uint64{101, 102}},
		{"https://www.bilibili.com/video/BV17x411w7KC?p=2&spm_id_from=333.999", []uint64{102}},
		{"https://www.bilibili.com/video/av170001?p=2&spm_id_from=333.999", []uint64{102}},
		{"jNQXAC9IVRw", []uint64{201}},
		{"https://youtu.be/jNQXAC9IVRw?si=tracking123456", []uint64{201}},
		{"bilibili", nil},
		{"watch", nil},
	}
	for _, tc := range cases {
		ids, err := svc.RecallMeta(ctx, svc.SplitMetaTerms(tc.query))
		if err != nil {
			t.Fatalf("RecallMeta(%q): %v", tc.query, err)
		}
		got := map[uint64]bool{}
		for _, id := range ids {
			got[id] = true
		}
		if len(got) != len(tc.wantIDs) {
			t.Fatalf("RecallMeta(%q) = %v, want %v", tc.query, ids, tc.wantIDs)
		}
		for _, want := range tc.wantIDs {
			if !got[want] {
				t.Fatalf("RecallMeta(%q) = %v, missing %d", tc.query, ids, want)
			}
		}
	}
}

func TestGroupedSubtitleTermQueryNormalizesBoostAcrossTermLengths(t *testing.T) {
	q1 := buildESSubtitleTermQuery("a")
	if q1 == nil || q1["term"].(map[string]any)["norm_seq.g1"] == nil {
		t.Fatalf("1-rune query unexpected: %+v", q1)
	}
	q2 := buildESSubtitleTermQuery("测试")
	if q2 == nil || q2["term"].(map[string]any)["norm_seq.g2"] == nil {
		t.Fatalf("2-rune query unexpected: %+v", q2)
	}
	qLong := buildESSubtitleTermQuery("异步编程入门教程")
	should := qLong["bool"].(map[string]any)["should"].([]any)
	if len(should) != 2 {
		t.Fatalf("expected fullQ + fallbackQ for >=3-rune term, got %d clauses", len(should))
	}
	g3Must := should[0].(map[string]any)["bool"].(map[string]any)["must"].([]any)
	if len(g3Must) != 6 {
		t.Fatalf("expected 6 unique g3 grams for 8-rune term, got %d", len(g3Must))
	}
	// Total boost of fullQ must sum to 2.5 regardless of term length.
	sum := 0.0
	for _, c := range g3Must {
		sum += c.(map[string]any)["term"].(map[string]any)["norm_seq.g3"].(map[string]any)["boost"].(float64)
	}
	if sum < 2.499 || sum > 2.501 {
		t.Fatalf("total g3 boost = %v, want 2.5", sum)
	}
}

func TestSnippetWindowCJKAndLatinJoining(t *testing.T) {
	cjkDoc := BuildDoc(1, "cc", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Text: "前面铺垫"},
		{StartMs: 1000, EndMs: 2000, Text: "今天聊聊"},
		{StartMs: 2000, EndMs: 3000, Text: "深度学习"},
		{StartMs: 3000, EndMs: 4000, Text: "后面总结"},
	})
	snip, hlStart, hlEnd := snippetWindow(cjkDoc, 1, 2)
	if snip != "前面铺垫 今天聊聊 深度学习 后面总结" {
		t.Fatalf("unpunctuated CJK snippet = %q", snip)
	}
	if got := string([]rune(snip)[hlStart:hlEnd]); got != "今天聊聊 深度学习" {
		t.Fatalf("CJK highlight = %q, want %q", got, "今天聊聊 深度学习")
	}

	punctDoc := BuildDoc(3, "cc", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Text: "前面铺垫。"},
		{StartMs: 1000, EndMs: 2000, Text: "今天聊聊，"},
		{StartMs: 2000, EndMs: 3000, Text: "深度学习！"},
		{StartMs: 3000, EndMs: 4000, Text: "后面总结。"},
	})
	pSnip, pStart, pEnd := snippetWindow(punctDoc, 1, 2)
	if pSnip != "前面铺垫。今天聊聊，深度学习！后面总结。" {
		t.Fatalf("punctuated CJK snippet = %q", pSnip)
	}
	if got := string([]rune(pSnip)[pStart:pEnd]); got != "今天聊聊，深度学习！" {
		t.Fatalf("punctuated CJK highlight = %q", got)
	}

	enDoc := BuildDoc(2, "cc", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Text: "intro"},
		{StartMs: 1000, EndMs: 2000, Text: "deep"},
		{StartMs: 2000, EndMs: 3000, Text: "learning"},
		{StartMs: 3000, EndMs: 4000, Text: "outro"},
	})
	enSnip, enStart, enEnd := snippetWindow(enDoc, 1, 2)
	if enSnip != "intro deep learning outro" {
		t.Fatalf("Latin snippet = %q", enSnip)
	}
	if got := string([]rune(enSnip)[enStart:enEnd]); got != "deep learning" {
		t.Fatalf("Latin highlight = %q, want %q", got, "deep learning")
	}

	longSegs := make([]subtitle.Segment, 0, 21)
	for i := int64(0); i < 10; i++ {
		longSegs = append(longSegs, subtitle.Segment{StartMs: i * 1000, EndMs: (i + 1) * 1000, Text: "前文一段完整台词内容"})
	}
	longSegs = append(longSegs, subtitle.Segment{StartMs: 10000, EndMs: 11000, Text: "命中核心台词"})
	for i := int64(0); i < 10; i++ {
		longSegs = append(longSegs, subtitle.Segment{StartMs: (11 + i) * 1000, EndMs: (12 + i) * 1000, Text: "后文一段完整台词内容"})
	}
	longDoc := BuildDoc(4, "asr", longSegs)
	lSnip, lStart, lEnd := snippetWindow(longDoc, 10, 10)
	if !strings.HasPrefix(lSnip, "…前文一段完整台词内容") || !strings.HasSuffix(lSnip, "后文一段完整台词内容…") {
		t.Fatalf("long context should truncate on cue boundaries with ellipsis: %q", lSnip)
	}
	if got := string([]rune(lSnip)[lStart:lEnd]); got != "命中核心台词" {
		t.Fatalf("long context highlight = %q, want %q", got, "命中核心台词")
	}
}

func TestImmutableSubtitleCachesAndKnobAwareQueryKeys(t *testing.T) {
	if got, want := subseqCacheKey("videos/42/cc_a1b2c3d4e5f6.json"), "upseek:subseq:v2:videos/42/cc_a1b2c3d4e5f6.json"; got != want {
		t.Fatalf("subseqCacheKey = %q, want %q", got, want)
	}
	if got, want := subdocCacheKey("videos/42/cc_a1b2c3d4e5f6.json"), "upseek:subdoc:v2:videos/42/cc_a1b2c3d4e5f6.json"; got != want {
		t.Fatalf("subdocCacheKey = %q, want %q", got, want)
	}

	svc := NewService(nil, nil, nil, nil, nil, nil)
	ctx := context.Background()
	subKey := svc.cacheKey(ctx, []string{"显卡"}, Filters{})
	if !strings.HasPrefix(subKey, "upseek:search:subtitle:300:2000:") {
		t.Fatalf("subtitle cacheKey missing default (candidates, m) prefix: %q", subKey)
	}
	allKey := svc.allCacheKey(ctx, "显卡", Filters{})
	if !strings.HasPrefix(allKey, "upseek:search:all:v4:300:2000:") {
		t.Fatalf("all cacheKey missing default (candidates, m) prefix: %q", allKey)
	}
}
