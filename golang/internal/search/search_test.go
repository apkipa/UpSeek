package search

import (
	"context"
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
	if doc.NormSeq != "你好世界" {
		t.Fatalf("norm seq %q", doc.NormSeq)
	}
	if len(doc.Anchors) != 2 {
		t.Fatalf("anchors %d: punctuation-only cue must not anchor", len(doc.Anchors))
	}
	if doc.Anchors[0].SeqStart != 0 || doc.Anchors[0].SeqEnd != 2 {
		t.Fatalf("anchor0 %+v", doc.Anchors[0])
	}
	if doc.Anchors[1].SeqStart != 2 || doc.Anchors[1].SeqEnd != 4 {
		t.Fatalf("anchor1 %+v", doc.Anchors[1])
	}
	if doc.Anchors[1].StartMs != 1000 || doc.Anchors[1].Spk != "S02" {
		t.Fatalf("anchor1 time/spk %+v", doc.Anchors[1])
	}
}

func TestIndexStoresAbsolutePositions(t *testing.T) {
	idx, err := OpenIndex(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer idx.Close()

	doc := BuildDoc(1, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 1000, Text: "你好世界"}})
	if err := Upsert(idx, doc, Meta{CreatorID: 3, Platform: "bilibili", PubTS: 100}); err != nil {
		t.Fatalf("upsert: %v", err)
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

	for _, tc := range []struct {
		field string
		term  string
		want  uint64
	}{
		{"g1", "好", 2},
		{"g2", "好世", 2},
		{"g3", "好世界", 2},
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
			t.Fatalf("%s term %q not found", tc.field, tc.term)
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
		{"jNQXAC9IVRw", []uint64{201}},
		{"https://youtu.be/jNQXAC9IVRw?si=tracking123456", []uint64{201}},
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
