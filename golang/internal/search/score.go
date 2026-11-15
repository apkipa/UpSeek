package search

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// TODO: 重新评估并修正以下历史边界项：
//  1. SplitTerms 用 Normalize 保留词项内部空白；对 "Hello，World" 得到 "hello world"，
//     若需强制合并拉丁词内标点需先明确语义。
//  2. isPunctAt 未覆盖 ［］ 等全角括号；isCJK 未覆盖汉字扩展 B 区 U+20000+。
//
// Tunables from DESIGN_v2 §5.1.
const (
	maxQueryRunes        = 64
	gapMax               = 20   // D_max: fragments closer than this belong to one hit
	decayScale           = 8.0  // D_0
	fieldDecayScale      = 64.0 // Gentle proximity scale for short structured fields (no gapMax cutoff)
	multiValueAlpha      = 0.95 // Secondary-fragment factor across '\x00'-joined multi-value fields (tags)
	splitAlpha           = 0.8  // α for a fragment split out of one query term
	DefaultCandidateDocs = 300  // Unconfigured search.subtitle.candidates BM25 coarse-recall cap
	minScore             = 0.05
	snippetRunes         = 80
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

type bigramSlot struct {
	key  uint64
	head int
	used bool
}

type bigramOcc struct {
	ti   int
	from int
	next int
}

// FindFragments computes maximal common substrings (length >= minLen) between
// each term and the document via a single-pass query-bigram index scan. It is
// mathematically identical to a full 2D LCP DP table while skipping 99%+ of
// non-matching positions and avoiding O(|T|*|D|) matrix allocations.
func FindFragments(terms []string, doc string, idf IDFFunc) []Fragment {
	if doc == "" || len(terms) == 0 {
		return nil
	}
	docRunes := []rune(doc)
	nDoc := len(docRunes)
	if nDoc == 0 {
		return nil
	}

	var (
		stackRunes  [8][]rune
		stackWeight [8]float64
		termRunes   [][]rune
		fullWeights []float64
	)
	if len(terms) <= len(stackRunes) {
		termRunes = stackRunes[:len(terms)]
		fullWeights = stackWeight[:len(terms)]
	} else {
		termRunes = make([][]rune, len(terms))
		fullWeights = make([]float64, len(terms))
	}

	numBigrams := 0
	hasSingle := false
	for ti, term := range terms {
		tr := []rune(term)
		termRunes[ti] = tr
		if len(tr) == 1 {
			hasSingle = true
			fullWeights[ti] = FragmentIDF(term, idf)
		} else if len(tr) >= 2 {
			numBigrams += len(tr) - 1
			fullWeights[ti] = float64(len(tr)) * FragmentIDF(term, idf)
		}
	}

	out := make([]Fragment, 0, 8)

	if hasSingle {
		for ti, tr := range termRunes {
			if len(tr) != 1 {
				continue
			}
			r0 := tr[0]
			w := fullWeights[ti]
			txt := terms[ti]
			for j, dr := range docRunes {
				if dr == r0 {
					out = append(out, Fragment{
						Term:     ti,
						TermFrom: 0,
						Pos:      j,
						Len:      1,
						Weight:   w,
						Split:    false,
						text:     txt,
					})
				}
			}
		}
	}

	if numBigrams == 0 || nDoc < 2 {
		return out
	}

	var (
		stackSlots [128]bigramSlot
		stackOccs  [64]bigramOcc
		slots      []bigramSlot
		occs       []bigramOcc
	)
	if numBigrams <= len(stackOccs) {
		slots = stackSlots[:]
		occs = stackOccs[:numBigrams]
	} else {
		capSlots := 128
		for capSlots < numBigrams*2 {
			capSlots <<= 1
		}
		slots = make([]bigramSlot, capSlots)
		occs = make([]bigramOcc, numBigrams)
	}
	slotMask := uint64(len(slots) - 1)

	var firstMask uint64
	occCursor := 0
	// Insert in reverse so head-prepended chains traverse in ascending (ti, from) order.
	for ti := len(termRunes) - 1; ti >= 0; ti-- {
		tr := termRunes[ti]
		if len(tr) < 2 {
			continue
		}
		for i := len(tr) - 2; i >= 0; i-- {
			r0, r1 := tr[i], tr[i+1]
			firstMask |= uint64(1) << ((uint32(r0) * 2654435761) >> 26)
			key := (uint64(uint32(r0)) << 32) | uint64(uint32(r1))
			h := (key * 11400714819323198485) >> 50
			pos := h & slotMask
			for slots[pos].used && slots[pos].key != key {
				pos = (pos + 1) & slotMask
			}
			if !slots[pos].used {
				slots[pos] = bigramSlot{key: key, head: -1, used: true}
			}
			occs[occCursor] = bigramOcc{ti: ti, from: i, next: slots[pos].head}
			slots[pos].head = occCursor
			occCursor++
		}
	}

	for j := 0; j+1 < nDoc; j++ {
		r0 := docRunes[j]
		if firstMask&(uint64(1)<<((uint32(r0)*2654435761)>>26)) == 0 {
			continue
		}
		key := (uint64(uint32(r0)) << 32) | uint64(uint32(docRunes[j+1]))
		pos := ((key * 11400714819323198485) >> 50) & slotMask
		found := false
		for slots[pos].used {
			if slots[pos].key == key {
				found = true
				break
			}
			pos = (pos + 1) & slotMask
		}
		if !found {
			continue
		}

		for idx := slots[pos].head; idx >= 0; idx = occs[idx].next {
			occ := occs[idx]
			tr := termRunes[occ.ti]
			i := occ.from
			if i > 0 && j > 0 && tr[i-1] == docRunes[j-1] {
				continue
			}
			l := 2
			maxL := len(tr) - i
			if rem := nDoc - j; rem < maxL {
				maxL = rem
			}
			for l < maxL && tr[i+l] == docRunes[j+l] {
				l++
			}
			split := i != 0 || l != len(tr)
			var (
				text   string
				weight float64
			)
			if !split {
				text = terms[occ.ti]
				weight = fullWeights[occ.ti]
			} else {
				text = string(tr[i : i+l])
				weight = float64(l) * FragmentIDF(text, idf)
			}
			out = append(out, Fragment{
				Term:     occ.ti,
				TermFrom: i,
				Pos:      j,
				Len:      l,
				Weight:   weight,
				Split:    split,
				text:     text,
			})
		}
	}
	return out
}

func effectiveFragWeight(f Fragment) float64 {
	if f.Split {
		return f.Weight * splitAlpha
	}
	return f.Weight
}

// Hit is one merged occurrence window.
type Hit struct {
	Start int // rune offset of the window in the document
	End   int
	Score float64
}

// ScoreWindows merges fragments into windows and applies the composite formula
// from DESIGN_v2 §5.1.
func ScoreWindows(frags []Fragment, terms []string, idf IDFFunc) []Hit {
	if len(frags) == 0 {
		return nil
	}
	sort.SliceStable(frags, func(i, j int) bool {
		if frags[i].Pos != frags[j].Pos {
			return frags[i].Pos < frags[j].Pos
		}
		if frags[i].Term != frags[j].Term {
			return frags[i].Term < frags[j].Term
		}
		return frags[i].TermFrom < frags[j].TermFrom
	})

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
	maxEff := 0.0
	for _, f := range win {
		if w := effectiveFragWeight(f); w > maxEff {
			maxEff = w
		}
	}

	tryAll := len(win) <= 64
	bestNum := -1.0
	for i, f := range win {
		if !tryAll && effectiveFragWeight(f) < maxEff {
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
	num := effectiveFragWeight(win[best])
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
	return effectiveFragWeight(f) / (1 + d/decayScale)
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

// ScoreField scores a normalized structured field (title, part_title, '\x00'-joined
// tags, or creator name/UID) in [0, 1] without ScoreWindows' gapMax=20 prose split
// (DESIGN_v2 §5.3). Query character spans remain strictly non-overlapping.
func ScoreField(terms []string, normText string, idf IDFFunc) float64 {
	if len(terms) == 0 || normText == "" {
		return 0
	}
	denom := 0.0
	for _, t := range terms {
		denom += TermWeight(t, idf)
	}
	if denom <= 0 {
		return 0
	}
	frags := FindFragments(terms, normText, idf)
	if len(frags) == 0 {
		return 0
	}

	eff := func(f Fragment) float64 {
		if f.Split {
			return f.Weight * splitAlpha
		}
		return f.Weight
	}

	if strings.ContainsRune(normText, '\x00') {
		byTerm := make(map[int][]int, len(terms))
		for i, f := range frags {
			byTerm[f.Term] = append(byTerm[f.Term], i)
		}
		bestTermScore := 0.0
		bestTerm := -1
		termScores := make(map[int]float64, len(byTerm))
		for term, idxs := range byTerm {
			s := maxTermIntervalSum(frags, idxs, eff)
			termScores[term] = s
			if s > bestTermScore {
				bestTermScore = s
				bestTerm = term
			}
		}
		num := 0.0
		for term, s := range termScores {
			if term == bestTerm {
				num += s
			} else {
				num += s * multiValueAlpha
			}
		}
		score := num / denom
		if score > 1 {
			score = 1
		}
		if score < minScore {
			return 0
		}
		return score
	}

	scorePair := func(f, anchor Fragment) float64 {
		// Fragments inside the same '\x00'-free field decay gently by rune gap.
		return eff(f) / (1 + float64(gapDistance(f, anchor))/fieldDecayScale)
	}

	bestNum := 0.0
	maxEff := 0.0
	for _, f := range frags {
		if w := eff(f); w > maxEff {
			maxEff = w
		}
	}
	tryAll := len(frags) <= 64
	for i, anchor := range frags {
		if !tryAll && eff(anchor) < maxEff {
			continue
		}
		num := eff(anchor) + selectFieldComplement(frags, i, scorePair)
		if num > bestNum {
			bestNum = num
		}
	}

	score := bestNum / denom
	if score > 1 {
		score = 1
	}
	if score < minScore {
		return 0
	}
	return score
}

func selectFieldComplement(frags []Fragment, best int, pairScore func(f, anchor Fragment) float64) float64 {
	anchor := frags[best]
	byTerm := make(map[int][]int, 4)
	for i := range frags {
		if i != best {
			byTerm[frags[i].Term] = append(byTerm[frags[i].Term], i)
		}
	}
	sum := 0.0
	val := func(f Fragment) float64 { return pairScore(f, anchor) }
	for term, idxs := range byTerm {
		if term != anchor.Term {
			sum += maxTermIntervalSum(frags, idxs, val)
			continue
		}
		var left, right []int
		for _, idx := range idxs {
			f := frags[idx]
			switch {
			case f.TermFrom+f.Len <= anchor.TermFrom:
				left = append(left, idx)
			case f.TermFrom >= anchor.TermFrom+anchor.Len:
				right = append(right, idx)
			}
		}
		sum += maxTermIntervalSum(frags, left, val)
		sum += maxTermIntervalSum(frags, right, val)
	}
	return sum
}

func maxTermIntervalSum(frags []Fragment, idxs []int, weightOf func(Fragment) float64) float64 {
	if len(idxs) == 0 {
		return 0
	}
	cp := make([]int, len(idxs))
	copy(cp, idxs)
	sort.SliceStable(cp, func(a, b int) bool {
		fa, fb := frags[cp[a]], frags[cp[b]]
		if fa.TermFrom+fa.Len != fb.TermFrom+fb.Len {
			return fa.TermFrom+fa.Len < fb.TermFrom+fb.Len
		}
		return fa.TermFrom < fb.TermFrom
	})
	n := len(cp)
	ends := make([]int, n)
	for i, idx := range cp {
		ends[i] = frags[idx].TermFrom + frags[idx].Len
	}
	dp := make([]float64, n+1)
	for i := 1; i <= n; i++ {
		f := frags[cp[i-1]]
		prev := sort.Search(n, func(j int) bool { return ends[j] > f.TermFrom })
		if cand := dp[prev] + weightOf(f); cand > dp[i-1] {
			dp[i] = cand
		} else {
			dp[i] = dp[i-1]
		}
	}
	return dp[n]
}
