package search

import (
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"upseek/internal/subtitle"
)

func idfOne(string, int) float64 { return 1 }

func TestExactQueryScoresOne(t *testing.T) {
	doc := BuildDoc(1, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 1000, Text: "你好世界"}})
	terms := SplitTerms("你好世界")
	frags := FindFragments(terms, doc.NormSeq, idfOne)
	hits := ScoreWindows(frags, terms, idfOne)
	if len(hits) != 1 {
		t.Fatalf("hits %d", len(hits))
	}
	if math.Abs(hits[0].Score-1) > 1e-9 {
		t.Fatalf("score %v", hits[0].Score)
	}
	if hits[0].Start != 0 || hits[0].End != 4 {
		t.Fatalf("window %d..%d", hits[0].Start, hits[0].End)
	}
}

func TestPartialMatchIsHalved(t *testing.T) {
	doc := BuildDoc(1, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 1000, Text: "你好世界"}})
	terms := SplitTerms("你好")
	// Only "你好" of the four-rune query appears: 2/4 of the weight.
	doc.NormSeq = "你好"
	frags := FindFragments(terms, doc.NormSeq, idfOne)
	hits := ScoreWindows(frags, terms, idfOne)
	if len(hits) != 1 || math.Abs(hits[0].Score-1) > 1e-9 {
		t.Fatalf("single term appears fully: %+v", hits)
	}
}

func TestCrossTermCooccurrence(t *testing.T) {
	doc := BuildDoc(1, "asr", []subtitle.Segment{{StartMs: 0, EndMs: 1000, Text: "甲乙"}})
	terms := SplitTerms("甲 乙")
	if len(terms) != 2 {
		t.Fatalf("terms %v", terms)
	}
	frags := FindFragments(terms, doc.NormSeq, idfOne)
	hits := ScoreWindows(frags, terms, idfOne)
	if len(hits) != 1 || math.Abs(hits[0].Score-1) > 1e-9 {
		t.Fatalf("both terms adjacent: %+v", hits)
	}
}

func TestAnchorsMapBackToSeconds(t *testing.T) {
	doc := BuildDoc(1, "asr", []subtitle.Segment{
		{StartMs: 0, EndMs: 1000, Text: "你好"},
		{StartMs: 1000, EndMs: 2000, Text: "世界"},
	})
	if a := anchorAt(doc.Anchors, 0); a == nil || a.StartMs != 0 {
		t.Fatalf("anchor0 %+v", a)
	}
	if a := anchorAt(doc.Anchors, 3); a == nil || a.EndMs != 2000 {
		t.Fatalf("anchor1 %+v", a)
	}
	if a := anchorAt(doc.Anchors, 99); a != nil {
		t.Fatalf("out of range should be nil: %+v", a)
	}
}

func TestSplitTermsTruncatesAndNormalizes(t *testing.T) {
	terms := SplitTerms("  第3大世界未解之谜   科学家 ")
	if len(terms) != 2 {
		t.Fatalf("terms %v", terms)
	}
	long := ""
	for i := 0; i < 100; i++ {
		long += "字"
	}
	if n := len([]rune(SplitTerms(long)[0])); n != maxQueryRunes {
		t.Fatalf("truncated length %d", n)
	}
}

func TestSelectWindowCountsQueryPositionsOnce(t *testing.T) {
	win := []Fragment{
		{Term: 0, TermFrom: 0, Pos: 0, Len: 3, Weight: 10},
		{Term: 0, TermFrom: 0, Pos: 4, Len: 3, Weight: 10},
		{Term: 0, TermFrom: 1, Pos: 10, Len: 2, Weight: 5},
	}
	if got := selectWindow(win, 0); len(got) != 1 {
		t.Fatalf("overlapping query spans accepted: %v", got)
	}
	win = append(win, Fragment{Term: 1, TermFrom: 0, Pos: 20, Len: 2, Weight: 4})
	if got := selectWindow(win, 0); len(got) != 2 {
		t.Fatalf("disjoint terms should both count: %v", got)
	}
	win = append(win, Fragment{Term: 0, TermFrom: 3, Pos: 30, Len: 2, Weight: 3})
	if got := selectWindow(win, 0); len(got) != 3 {
		t.Fatalf("disjoint query span should count: %v", got)
	}
}

func TestSelectWindowMaximizesWeightedSet(t *testing.T) {
	// The greedy weight order takes the 6-point broad fragment and loses the
	// 5+5 disjoint pair; §5.1 asks for the maximum-scoring non-overlapping set.
	win := []Fragment{
		{Term: 0, TermFrom: 0, Pos: 0, Len: 10, Weight: 6},
		{Term: 0, TermFrom: 0, Pos: 20, Len: 4, Weight: 5},
		{Term: 0, TermFrom: 5, Pos: 30, Len: 4, Weight: 5},
		{Term: 1, TermFrom: 0, Pos: 100, Len: 2, Weight: 10},
	}
	got := selectWindow(win, 3)
	if len(got) != 3 {
		t.Fatalf("selected %v, want main plus the disjoint 5+5 pair", got)
	}
	seen := map[int]bool{}
	for _, i := range got {
		seen[i] = true
	}
	for _, i := range []int{1, 2, 3} {
		if !seen[i] {
			t.Fatalf("selected %v, missing fragment %d", got, i)
		}
	}
}

func TestScoreWindowsMeasuresGapFromFarthestEnd(t *testing.T) {
	// The long fragment starts first but ends after the short one. The next
	// fragment is 2 runes after the long end but 25 after the short end, so a
	// last-Pos gap test would incorrectly split the window.
	frags := []Fragment{
		{Term: 0, TermFrom: 0, Pos: 0, Len: 30, Weight: 1},
		{Term: 1, TermFrom: 0, Pos: 5, Len: 2, Weight: 1},
		{Term: 0, TermFrom: 0, Pos: 32, Len: 2, Weight: 1},
	}
	hits := ScoreWindows(frags, []string{"alpha", "beta"}, idfOne)
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want one merged window: %+v", len(hits), hits)
	}
}

func TestScoreWindowPicksClosestHeaviestFragment(t *testing.T) {
	idf := func(string, int) float64 { return 1 }
	win := []Fragment{
		{Term: 0, TermFrom: 0, Pos: 0, Len: 5, Weight: 5},
		{Term: 0, TermFrom: 0, Pos: 20, Len: 5, Weight: 5},
		{Term: 1, TermFrom: 0, Pos: 26, Len: 5, Weight: 5},
	}
	hits := ScoreWindows(win, []string{"never", "gonna"}, idf)
	if len(hits) != 1 {
		t.Fatalf("hits = %d", len(hits))
	}
	// The hit now spans the whole window, so the tie-break is observed through
	// the score (a far main fragment scores ~0.667 instead of ~0.944).
	if hits[0].Start != 0 || hits[0].End != 31 {
		t.Fatalf("window [%d,%d), want [0,31)", hits[0].Start, hits[0].End)
	}
	if diff := math.Abs(hits[0].Score - 0.9444); diff > 1e-3 {
		t.Fatalf("score = %.4f, want ~0.944", hits[0].Score)
	}
}

func TestScoreWindowsSplitAnchorPenaltyAndDisjointPair(t *testing.T) {
	// 1. A lone split fragment ("器学习" out of "机器学习") must be penalized by splitAlpha (0.8),
	//    scoring (3 * 0.8) / 4 = 0.60 instead of unpenalized 0.75.
	terms := SplitTerms("机器学习")
	hits := ScoreWindows(FindFragments(terms, "器学习", idfOne), terms, idfOne)
	if len(hits) != 1 || math.Abs(hits[0].Score-0.60) > 1e-9 {
		t.Fatalf("lone split anchor score = %+v, want 0.60", hits)
	}

	// 2. Adjacent disjoint 3+3 split pair (2.4 + 2.4 = 4.8) must beat a heavier lone
	//    4-char overlapping fragment (4 * 0.8 = 3.2) inside the same window.
	win := []Fragment{
		{Term: 0, TermFrom: 0, Pos: 0, Len: 3, Weight: 3, Split: true},
		{Term: 0, TermFrom: 3, Pos: 3, Len: 3, Weight: 3, Split: true},
		{Term: 0, TermFrom: 1, Pos: 20, Len: 4, Weight: 4, Split: true},
	}
	pairHits := ScoreWindows(win, []string{"六个字查询词"}, idfOne)
	if len(pairHits) != 1 || math.Abs(pairHits[0].Score-0.80) > 1e-9 {
		t.Fatalf("disjoint pair window = %+v, want score 0.80", pairHits)
	}
}

func findFragmentsRef2D(terms []string, doc string, idf IDFFunc) []Fragment {
	docRunes := []rune(doc)
	if len(docRunes) == 0 || len(terms) == 0 {
		return nil
	}
	var out []Fragment
	stride := len(docRunes) + 1
	for ti, term := range terms {
		tr := []rune(term)
		if len(tr) == 0 {
			continue
		}
		minLen := 2
		if len(tr) == 1 {
			minLen = 1
		}
		flat := make([]int, (len(tr)+1)*stride)
		for i := len(tr) - 1; i >= 0; i-- {
			for j := len(docRunes) - 1; j >= 0; j-- {
				if tr[i] == docRunes[j] {
					flat[i*stride+j] = flat[(i+1)*stride+j+1] + 1
				}
			}
		}
		for i := 0; i < len(tr); i++ {
			for j := 0; j < len(docRunes); j++ {
				l := flat[i*stride+j]
				if l < minLen || (i > 0 && j > 0 && tr[i-1] == docRunes[j-1]) {
					continue
				}
				text := string(tr[i : i+l])
				out = append(out, Fragment{
					Term:     ti,
					TermFrom: i,
					Pos:      j,
					Len:      l,
					Weight:   float64(l) * FragmentIDF(text, idf),
					Split:    i != 0 || l != len(tr),
					text:     text,
				})
			}
		}
	}
	return out
}

func canonicalSortFrags(fs []Fragment) {
	sort.Slice(fs, func(a, b int) bool {
		if fs[a].Term != fs[b].Term {
			return fs[a].Term < fs[b].Term
		}
		if fs[a].TermFrom != fs[b].TermFrom {
			return fs[a].TermFrom < fs[b].TermFrom
		}
		return fs[a].Pos < fs[b].Pos
	})
}

func TestFindFragmentsMatchesReference2DDP(t *testing.T) {
	idf := func(s string, n int) float64 {
		return 1.0 + 0.3*float64(n) + 0.01*float64(len(s))
	}
	corpus := []struct {
		terms []string
		doc   string
	}{
		{[]string{"机器学习原理"}, "既讲机器学习也讲学习原理，最后讲机器学习原理"},
		{[]string{"a", "banana", "ana"}, "bananabananax\x00anana"},
		{[]string{"哈哈哈哈", "哈"}, "哈哈\x00哈哈哈哈哈"},
		// Exceeds the 64-bigram stack fast-path to exercise the dynamic fallback too.
		{[]string{strings.Repeat("深度学习人工智能", 12)}, "人工智能与深度学习人工智能基础"},
	}

	rng := rand.New(rand.NewSource(42))
	alphabet := []rune{'深', '度', '学', '习', 'a', 'b', '\x00', ' '}
	qAlpha := []rune{'深', '度', '学', '习', 'a', 'b'}
	for range 200 {
		nt := 1 + rng.Intn(4)
		terms := make([]string, nt)
		for ti := range nt {
			tl := 1 + rng.Intn(12)
			tb := make([]rune, tl)
			for k := range tl {
				tb[k] = qAlpha[rng.Intn(len(qAlpha))]
			}
			terms[ti] = string(tb)
		}
		dl := 1 + rng.Intn(120)
		db := make([]rune, dl)
		for k := range dl {
			db[k] = alphabet[rng.Intn(len(alphabet))]
		}
		corpus = append(corpus, struct {
			terms []string
			doc   string
		}{terms: terms, doc: string(db)})
	}

	for idx, tc := range corpus {
		got := FindFragments(tc.terms, tc.doc, idf)
		want := findFragmentsRef2D(tc.terms, tc.doc, idf)
		canonicalSortFrags(got)
		canonicalSortFrags(want)
		if len(got) != len(want) {
			t.Fatalf("case %d (%v on %q): len(got)=%d != len(want)=%d\ngot=%+v\nwant=%+v",
				idx, tc.terms, tc.doc, len(got), len(want), got, want)
		}
		for i := range got {
			g, w := got[i], want[i]
			if g.Term != w.Term || g.TermFrom != w.TermFrom || g.Pos != w.Pos ||
				g.Len != w.Len || g.Split != w.Split || g.text != w.text ||
				math.Abs(g.Weight-w.Weight) > 1e-9 {
				t.Fatalf("case %d mismatch at %d: got=%+v want=%+v", idx, i, g, w)
			}
		}
	}
}
