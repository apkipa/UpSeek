package search

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// TODO: 重新评估并修正以下与 DESIGN_v2 §5.1 的偏差：
//  1. BuildDoc 未按 StartMs 排序，直接按调用方顺序拼 norm_seq/anchors；当前调用方
//     恰好有序，但函数本身没有这个不变量。应在 BuildDoc 内稳定排序，或显式校验
//     并返回错误。
//  2. snippetWindow 用 " " 拼接 fromSeg..toSeg 的原文，中文字幕段之间会插入原文
//     没有的空格；需确定段间连接符，并同步修正 HLStart/HLEnd。
//  3. SplitTerms 用 Normalize 保留词项内部空白；§5.1 又要求 Query 侧内部空白删除。
//     对 "Hello，World" 两种规则分别得到 "hello world" 与 "helloworld"，需先定
//     语义再改。
//  4. isPunctAt 未覆盖 ［］ 等全角括号；isCJK 未覆盖汉字扩展 B 区 U+20000+。
//
// Tunables from DESIGN_v2 §5.1. They are provisional until the local benchmark
// fixes them; the values only need to stay consistent between call sites.
const (
	maxQueryRunes = 64
	gapMax        = 20  // D_max: fragments closer than this belong to one hit
	decayScale    = 8.0 // D_0
	splitAlpha    = 0.8 // α for a fragment split out of one query term
	candidateDocs = 200 // C
	minScore      = 0.05
	snippetRunes  = 80
)

// Fragment is one maximal common substring between a query term and a document.
type Fragment struct {
	Term     int // index into the term list
	TermFrom int // rune offset inside the term
	Pos      int // rune offset inside the document
	Len      int // rune length
	Weight   float64
	Split    bool // proper substring of the term (intra-term break)
	text     string
}

// IDFFunc returns idf for an n-gram field with size n.
type IDFFunc func(term string, n int) float64

// SplitTerms splits the raw query on whitespace first, then normalizes each
// term. Normalizing before splitting would merge terms: normalization removes
// the space between two CJK characters, which is exactly a word boundary here.
func SplitTerms(query string) []string {
	raw := strings.Fields(query)
	out := make([]string, 0, len(raw))
	budget := maxQueryRunes
	for _, field := range raw {
		if budget <= 0 {
			break
		}
		term := Normalize(field)
		if term == "" {
			continue
		}
		runes := []rune(term)
		if len(runes) > budget {
			runes = runes[:budget]
		}
		budget -= len(runes)
		out = append(out, string(runes))
	}
	return out
}

// TermWeight is w(w_k) = |w_k| * IDF(w_k), where IDF takes the rarest n-gram.
func TermWeight(term string, idf IDFFunc) float64 {
	return float64(utf8.RuneCountInString(term)) * FragmentIDF(term, idf)
}

// FragmentIDF is the max IDF over all 1..3-grams contained in s.
func FragmentIDF(s string, idf IDFFunc) float64 {
	r := []rune(s)
	best := 0.0
	for n := 1; n <= 3; n++ {
		for i := 0; i+n <= len(r); i++ {
			if v := idf(string(r[i:i+n]), n); v > best {
				best = v
			}
		}
	}
	return best
}

// FindFragments computes maximal common substrings (length >= minLen) between
// each term and the document. The DP is O(m*n) per term and is exact, so a
// partial match never reports a non-maximal block.
func FindFragments(terms []string, doc string, idf IDFFunc) []Fragment {
	docRunes := []rune(doc)
	if len(docRunes) == 0 || len(terms) == 0 {
		return nil
	}
	out := make([]Fragment, 0, 8)
	stride := len(docRunes) + 1
	var flat []int

	for ti, term := range terms {
		tr := []rune(term)
		if len(tr) == 0 {
			continue
		}
		minLen := 2
		if len(tr) == 1 {
			minLen = 1
		}

		// lcp[(i)*stride + j] = length of the common prefix of term[i:] and doc[j:].
		need := (len(tr) + 1) * stride
		if cap(flat) < need {
			flat = make([]int, need)
		} else {
			flat = flat[:need]
			clear(flat)
		}
		for i := len(tr) - 1; i >= 0; i-- {
			row := flat[i*stride : (i+1)*stride]
			nextRow := flat[(i+1)*stride : (i+2)*stride]
			tiRune := tr[i]
			for j := len(docRunes) - 1; j >= 0; j-- {
				if tiRune == docRunes[j] {
					row[j] = nextRow[j+1] + 1
				}
			}
		}

		for i := 0; i < len(tr); i++ {
			row := flat[i*stride : (i+1)*stride]
			for j := 0; j < len(docRunes); j++ {
				l := row[j]
				if l < minLen {
					continue
				}
				// Maximal only: the match cannot be extended to the left.
				if i > 0 && j > 0 && tr[i-1] == docRunes[j-1] {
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

// Hit is one merged occurrence window.
type Hit struct {
	Start int // rune offset of the window in the document
	End   int
	Score float64
}

// ScoreWindows merges fragments into windows and applies the composite formula
// from DESIGN_v2 §5.1 step 5.
func ScoreWindows(frags []Fragment, terms []string, idf IDFFunc) []Hit {
	if len(frags) == 0 {
		return nil
	}
	sort.Slice(frags, func(i, j int) bool { return frags[i].Pos < frags[j].Pos })

	denom := 0.0
	for _, t := range terms {
		denom += TermWeight(t, idf)
	}
	if denom <= 0 {
		return nil
	}

	var hits []Hit
	cur := []Fragment{frags[0]}
	// A long fragment can start before a shorter one but end after it, so the
	// merge gap is measured from the window's farthest end, not the last Pos.
	windowMaxEnd := frags[0].Pos + frags[0].Len
	flush := func() {
		h := scoreWindow(cur, denom)
		if h.Score >= minScore {
			hits = append(hits, h)
		}
	}
	for _, f := range frags[1:] {
		if f.Pos-windowMaxEnd <= gapMax {
			cur = append(cur, f)
			if end := f.Pos + f.Len; end > windowMaxEnd {
				windowMaxEnd = end
			}
			continue
		}
		flush()
		cur = []Fragment{f}
		windowMaxEnd = f.Pos + f.Len
	}
	flush()
	return hits
}

func scoreWindow(win []Fragment, denom float64) Hit {
	maxWeight := 0.0
	for _, f := range win {
		if f.Weight > maxWeight {
			maxWeight = f.Weight
		}
	}

	// Ties for the heaviest fragment are resolved by the total window score: the
	// occurrence closest to its partners wins, which is what "得分最大的一组片段"
	// asks for when a term repeats inside one window.
	bestNum := -1.0
	for i, f := range win {
		if f.Weight != maxWeight {
			continue
		}
		if num := windowScore(win, i); num > bestNum {
			bestNum = num
		}
	}
	score := bestNum / denom
	if score > 1 {
		score = 1
	}
	start, end := win[0].Pos, win[0].Pos+win[0].Len
	for _, f := range win {
		if f.Pos < start {
			start = f.Pos
		}
		if f.Pos+f.Len > end {
			end = f.Pos + f.Len
		}
	}
	return Hit{Start: start, End: end, Score: score}
}

// windowScore sums the accepted fragments around one chosen main fragment.
func windowScore(win []Fragment, best int) float64 {
	num := win[best].Weight
	for _, i := range selectWindow(win, best) {
		if i == best {
			continue
		}
		num += fragmentScore(win[i], win[best])
	}
	return num
}

func fragmentScore(f, best Fragment) float64 {
	d := float64(gapDistance(f, best))
	alpha := 1.0
	if f.Split {
		alpha = splitAlpha
	}
	return f.Weight * alpha / (1 + d/decayScale)
}

// selectWindow returns a maximum-score set of non-overlapping query spans for
// one window. The main fragment is fixed; every other fragment is an interval
// on its own query term, so the rest is weighted interval scheduling rather
// than the weight-descending greedy that would miss a heavier combination.
func selectWindow(win []Fragment, best int) []int {
	accepted := make([]int, 0, len(win))
	accepted = append(accepted, best)
	bestFrag := win[best]

	byTerm := make(map[int][]int, len(win))
	for i := range win {
		if i != best {
			byTerm[win[i].Term] = append(byTerm[win[i].Term], i)
		}
	}
	for term, idxs := range byTerm {
		if term != bestFrag.Term {
			accepted = append(accepted, maxWeightSet(win, idxs, bestFrag)...)
			continue
		}
		var left, right []int
		for _, i := range idxs {
			f := win[i]
			switch {
			case f.TermFrom+f.Len <= bestFrag.TermFrom:
				left = append(left, i)
			case f.TermFrom >= bestFrag.TermFrom+bestFrag.Len:
				right = append(right, i)
			}
		}
		accepted = append(accepted, maxWeightSet(win, left, bestFrag)...)
		accepted = append(accepted, maxWeightSet(win, right, bestFrag)...)
	}
	return accepted
}

// maxWeightSet solves weighted interval scheduling over fragments of one query
// term. It is O(k log k) and is exact, so selectWindow really returns the
// highest-scoring non-overlapping set (§5.1).
func maxWeightSet(win []Fragment, idxs []int, best Fragment) []int {
	if len(idxs) == 0 {
		return nil
	}
	sort.SliceStable(idxs, func(a, b int) bool {
		fa, fb := win[idxs[a]], win[idxs[b]]
		if fa.TermFrom+fa.Len != fb.TermFrom+fb.Len {
			return fa.TermFrom+fa.Len < fb.TermFrom+fb.Len
		}
		if fa.TermFrom != fb.TermFrom {
			return fa.TermFrom < fb.TermFrom
		}
		return idxs[a] < idxs[b]
	})

	n := len(idxs)
	ends := make([]int, n)
	for i, idx := range idxs {
		ends[i] = win[idx].TermFrom + win[idx].Len
	}
	dp := make([]float64, n+1)
	prev := make([]int, n+1)
	take := make([]bool, n+1)
	for i := 1; i <= n; i++ {
		f := win[idxs[i-1]]
		prev[i] = sort.Search(n, func(j int) bool { return ends[j] > f.TermFrom })
		cand := dp[prev[i]] + fragmentScore(f, best)
		if cand > dp[i-1] {
			dp[i] = cand
			take[i] = true
		} else {
			dp[i] = dp[i-1]
		}
	}

	out := make([]int, 0, n)
	for i := n; i > 0; {
		if take[i] {
			out = append(out, idxs[i-1])
			i = prev[i]
			continue
		}
		i--
	}
	return out
}

// gapDistance is the rune distance between two fragments (0 when adjacent).
func gapDistance(a, b Fragment) int {
	aEnd, bEnd := a.Pos+a.Len, b.Pos+b.Len
	switch {
	case aEnd <= b.Pos:
		return b.Pos - aEnd
	case bEnd <= a.Pos:
		return a.Pos - bEnd
	}
	return 0
}
