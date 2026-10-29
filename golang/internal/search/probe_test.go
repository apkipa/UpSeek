package search

import (
	"os"
	"testing"

	"github.com/blevesearch/bleve/v2"
)

// TestProbeExistingIndex opens a live index directory to inspect what the
// pipeline wrote. It is skipped unless UPSEEK_PROBE_INDEX is set.
func TestProbeExistingIndex(t *testing.T) {
	dir := os.Getenv("UPSEEK_PROBE_INDEX")
	if dir == "" {
		t.Skip("set UPSEEK_PROBE_INDEX")
	}
	idx, err := bleve.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer idx.Close()

	adv, err := idx.Advanced()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := adv.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	count, _ := reader.DocCount()
	fields, _ := reader.Fields()
	t.Logf("docs=%d fields=%v", count, fields)

	for _, tc := range []struct{ field, term string }{{"g1", "s"}, {"g3", "stu"}, {"g3", "tub"}} {
		term, field := tc.term, tc.field
		tfr, err := reader.TermFieldReader(t.Context(), []byte(term), field, true, true, true)
		if err != nil {
			t.Fatalf("%s: %v", term, err)
		}
		pre, _ := tfr.Next(nil)
		if pre == nil {
			t.Logf("%s %q: missing", field, term)
		} else if len(pre.Vectors) > 0 {
			t.Logf("%s %q: pos=%d", field, term, pre.Vectors[0].Pos)
		}
		tfr.Close()
	}
}
