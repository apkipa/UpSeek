package search

import (
	"testing"

	"upseek/internal/subtitle"
)

func TestNormalizeCaseMask(t *testing.T) {
	out, mask := NormalizeWithCase("Hello World")
	if out != "hello world" || mask != "10000010000" {
		t.Fatalf("out=%q mask=%q", out, mask)
	}
	out, mask = NormalizeWithCase("ＡＢＣ，中文")
	if out != "abc中文" || mask != "11100" {
		t.Fatalf("fullwidth out=%q mask=%q", out, mask)
	}
	if out, mask := NormalizeWithCase("中文"); out != "中文" || mask != "00" {
		t.Fatalf("cjk out=%q mask=%q", out, mask)
	}
}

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

func TestBuildDocCarriesCaseMask(t *testing.T) {
	doc := BuildDoc(1, "cc", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Text: "Hello"},
		{StartMs: 1000, EndMs: 2000, Text: "World"},
	})
	if doc.NormSeq != "hello world" {
		t.Fatalf("norm=%q", doc.NormSeq)
	}
	if doc.CaseMask != "10000010000" {
		t.Fatalf("mask=%q", doc.CaseMask)
	}
}
