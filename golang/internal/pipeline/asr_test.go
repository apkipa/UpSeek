package pipeline

import (
	"testing"

	"upseek/internal/infer"
)

func TestMergeSeamPicksNearestBoundary(t *testing.T) {
	left := []infer.Segment{
		{StartMs: 0, EndMs: 1000, Text: "a"},
		{StartMs: 1000, EndMs: 2000, Text: "b"},
		{StartMs: 2000, EndMs: 3000, Text: "c"},
	}
	right := []infer.Segment{
		{StartMs: 2000, EndMs: 3000, Text: "c"},
		{StartMs: 3000, EndMs: 4000, Text: "d"},
	}
	// Overlap window [2000, 2100]; midpoint 2050. The seam must stay monotonic
	// and must not repeat the same sentence from both sides.
	got := mergeSeam(left, right, 2000, 2100)
	if len(got) != 4 {
		t.Fatalf("expected 4 segments, got %d: %+v", len(got), got)
	}
	for i := 1; i < len(got); i++ {
		if got[i].StartMs < got[i-1].StartMs {
			t.Fatalf("non monotonic at %d: %+v", i, got)
		}
		if got[i].StartMs == got[i-1].StartMs && got[i].Text == got[i-1].Text {
			t.Fatalf("duplicate segment at %d: %+v", i, got)
		}
	}
	if got[len(got)-1].Text != "d" {
		t.Fatalf("tail mismatch: %+v", got)
	}
}

func TestDedupeTextDropsRepeatedPrefix(t *testing.T) {
	if got := dedupeText("我们下期再见", "再见各位"); got != "各位" {
		t.Fatalf("got %q", got)
	}
	if got := dedupeText("abc", "xyz"); got != "xyz" {
		t.Fatalf("got %q", got)
	}
	// The aligned span is longer than the suffix/prefix overlap: the seam
	// repeats a whole clause that starts at the right side. A suffix-only
	// matcher would keep "机器学习" duplicated.
	if got := dedupeText("我们先说机器学习很有意思", "机器学习很有意思，但也很难"); got != "，但也很难" {
		t.Fatalf("LCS alignment got %q", got)
	}
}

func TestWAVSegmentSlicesAtMilliseconds(t *testing.T) {
	// 1 second of silence: 16000 samples * 2 bytes.
	pcm := make([]byte, 32000)
	wav := wavFile(pcm)
	if len(wav) != 44+32000 {
		t.Fatalf("wav size %d", len(wav))
	}
	if string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatal("bad header")
	}
}

func TestTagSpeakers(t *testing.T) {
	segs := []infer.Segment{{Spk: "S01", Text: "a"}, {Spk: "", Text: "b"}}
	tagSpeakers(segs, 2)
	if segs[0].Spk != "S01@2" {
		t.Fatalf("spk = %q", segs[0].Spk)
	}
	if segs[1].Spk != "" {
		t.Fatalf("empty speaker must stay empty, got %q", segs[1].Spk)
	}
}
