package search

import (
	"testing"

	"upseek/internal/subtitle"
)

func TestNormalizeTreatsSingleQuotesAsPausePunctuation(t *testing.T) {
	for _, in := range []string{"他说‘你好’", "他说'你好'", "他说“你好”"} {
		if out := Normalize(in); out != "他说你好" {
			t.Fatalf("Normalize(%q) = %q", in, out)
		}
	}
	if out := Normalize("don't stop"); out != "don't stop" {
		t.Fatalf("apostrophe between Latin letters must survive: %q", out)
	}
}

func TestBuildDocSortsAndIsolatesSilenceAndSpeakers(t *testing.T) {
	// 1. Out-of-order input cues must be stably sorted without mutating caller slice.
	raw := []subtitle.Segment{
		{StartMs: 1200, EndMs: 2000, Spk: "S01", Text: "学习"},
		{StartMs: 0, EndMs: 1000, Spk: "S01", Text: "深度"},
	}
	doc := BuildDoc(1, "asr", raw)
	if raw[0].Text != "学习" {
		t.Fatalf("caller slice was mutated: %+v", raw)
	}
	if doc.NormSeq != "深度学习" {
		t.Fatalf("same-speaker short gap should stay contiguous, got %q", doc.NormSeq)
	}

	// 2. Long silence (> 5s) must prevent both phantom word fusion and 3-minute window merging.
	longGap := BuildDoc(2, "asr", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Spk: "S01", Text: "这个显卡"},
		{StartMs: 180_000, EndMs: 182_000, Spk: "S01", Text: "温度太高"},
	})
	if frags := FindFragments(SplitTerms("卡温"), longGap.NormSeq, idfOne); len(frags) != 0 {
		t.Fatalf("phantom cross-silence word matched: %+v", frags)
	}
	hits := ScoreWindows(FindFragments(SplitTerms("显卡 温度"), longGap.NormSeq, idfOne), SplitTerms("显卡 温度"), idfOne)
	if len(hits) != 2 {
		t.Fatalf("3-minute silence must split into 2 separate windows, got %d: %+v", len(hits), hits)
	}
}
