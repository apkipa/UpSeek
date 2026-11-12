package search

import (
	"context"
	"testing"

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
