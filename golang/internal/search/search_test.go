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

func TestIndexOmitsSubtitleTermVectorsAndKeepsMetaPositions(t *testing.T) {
	idx, err := OpenIndex(t.TempDir(), 2)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer idx.Close()

	doc := BuildDoc(1, "asr", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Spk: "S01", Text: "你好"},
		{StartMs: 1000, EndMs: 2000, Spk: "S02", Text: "世界"},
	})
	if err := Upsert(idx, doc, Meta{CreatorID: 3, Platform: "bilibili", PubTS: 100}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := UpsertMeta(idx, 2, []string{"你好世界"}, Meta{CreatorID: 3, Platform: "bilibili", PubTS: 100}); err != nil {
		t.Fatalf("upsert meta: %v", err)
	}

	adv, err := idx.Advanced()
	if err != nil {
		t.Fatalf("advanced: %v", err)
	}
	reader, err := adv.Reader()
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer reader.Close()

	// 1. Subtitle g2 must NOT store term vectors and must NOT emit '\x00' cross-boundary grams.
	tfrCross, err := reader.TermFieldReader(context.Background(), []byte("好\x00"), "g2", false, false, true)
	if err != nil {
		t.Fatalf("g2 cross reader: %v", err)
	}
	if tfrCross.Count() != 0 {
		t.Fatalf("tokenizer leaked '\\x00' token into g2")
	}
	tfrCross.Close()

	tfrSub, err := reader.TermFieldReader(context.Background(), []byte("你好"), "g2", true, false, true)
	if err != nil {
		t.Fatalf("g2你好 reader: %v", err)
	}
	preSub, err := tfrSub.Next(nil)
	if err != nil || preSub == nil {
		t.Fatalf("g2你好 missing: %v", err)
	}
	if len(preSub.Vectors) != 0 {
		t.Fatalf("expected g2 to omit term vectors, got %+v", preSub.Vectors)
	}
	tfrSub.Close()

	// 2. Meta mg2/mg3 MUST retain exact absolute positions for PhraseQuery.
	for _, tc := range []struct {
		field string
		term  string
		want  uint64
	}{
		{"mg2", "好世", 2},
		{"mg3", "好世界", 2},
	} {
		tfr, err := reader.TermFieldReader(context.Background(), []byte(tc.term), tc.field, false, false, true)
		if err != nil {
			t.Fatalf("%s/%s reader: %v", tc.field, tc.term, err)
		}
		pre, err := tfr.Next(nil)
		if err != nil {
			t.Fatalf("%s next: %v", tc.field, err)
		}
		if pre == nil || len(pre.Vectors) == 0 {
			t.Fatalf("%s term %q missing vectors", tc.field, tc.term)
		}
		if pre.Vectors[0].Pos != tc.want {
			t.Fatalf("%s term %q pos = %d, want %d", tc.field, tc.term, pre.Vectors[0].Pos, tc.want)
		}
		tfr.Close()
	}
}

func TestIndexMetaAndRecallByBVAVYouTubeAndTrackingURL(t *testing.T) {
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

	if err := svc.IndexMeta(101, "第一期 访谈", "上篇", "https://www.bilibili.com/video/BV17x411w7KC", []string{"科普"}, Meta{CreatorID: 1, Platform: "bilibili"}); err != nil {
		t.Fatalf("index bili p1: %v", err)
	}
	if err := svc.IndexMeta(102, "第一期 访谈", "下篇", "https://www.bilibili.com/video/BV17x411w7KC?p=2", []string{"科普"}, Meta{CreatorID: 1, Platform: "bilibili"}); err != nil {
		t.Fatalf("index bili p2: %v", err)
	}
	if err := svc.IndexMeta(201, "Me at the zoo", "", "https://www.youtube.com/watch?v=jNQXAC9IVRw", nil, Meta{CreatorID: 2, Platform: "youtube"}); err != nil {
		t.Fatalf("index yt: %v", err)
	}

	ctx := context.Background()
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

func TestBM25GroupedRecallSurvivesLongModifierSpam(t *testing.T) {
	idx, err := OpenIndex(t.TempDir(), 2)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer idx.Close()

	svc := NewService(idx, nil, nil, nil, nil, nil)

	// Index 60 decoy videos repeating the 8-rune modifier 25 times without "rust".
	spam := ""
	for range 25 {
		spam += "异步编程入门教程讲解"
	}
	for id := uint64(1); id <= 60; id++ {
		d := BuildDoc(id, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 10000, Text: spam}})
		if err := Upsert(idx, d, Meta{CreatorID: 1, Platform: "bilibili", PubTS: 100}); err != nil {
			t.Fatalf("upsert decoy %d: %v", id, err)
		}
	}
	// Target video mentions both "rust" and the modifier only once.
	target := BuildDoc(999, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 3000, Text: "今天用 Rust 写异步编程入门教程"}})
	if err := Upsert(idx, target, Meta{CreatorID: 1, Platform: "bilibili", PubTS: 100}); err != nil {
		t.Fatalf("upsert target: %v", err)
	}

	// Even with a tight limit=10 (< 60 decoys), target 999:asr MUST rank #1 in coarse recall.
	ids, err := svc.recall(context.Background(), SplitTerms("Rust 异步编程入门教程"), 10, Filters{})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(ids) == 0 || ids[0] != "999:asr" {
		t.Fatalf("expected 999:asr at rank 0 ahead of modifier-spam decoys, got %v", ids)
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
	if snip != "前面铺垫今天聊聊深度学习后面总结" {
		t.Fatalf("CJK snippet inserted spurious spaces: %q", snip)
	}
	if got := string([]rune(snip)[hlStart:hlEnd]); got != "今天聊聊深度学习" {
		t.Fatalf("CJK highlight = %q, want %q", got, "今天聊聊深度学习")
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
