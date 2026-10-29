package search

import (
	_ "embed"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

//go:embed opencc/TSCharacters.txt
var tsCharacters string

// tsMap is the OpenCC TSCharacters single-character table, first candidate only.
// It stays context-free on purpose: phrase tables shift match boundaries and
// were rejected in DESIGN_v2 §5.1.
var tsMap = func() map[rune]rune {
	m := make(map[rune]rune, 4096)
	for _, line := range strings.Split(tsCharacters, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		src := []rune(strings.TrimSpace(parts[0]))
		dst := strings.Fields(parts[1])
		if len(src) != 1 || len(dst) == 0 {
			continue
		}
		d := []rune(dst[0])
		if len(d) != 1 || src[0] == d[0] {
			continue
		}
		m[src[0]] = d[0]
	}
	return m
}()

// Normalize is the one normalization used by both indexing and querying:
// NFKC, case folding, traditional to simplified, curly quotes to straight, and
// punctuation that counts as whitespace.
func Normalize(s string) string {
	out, _ := normalizeMasked(s)
	return out
}

// NormalizeWithCase also reports one '0'/'1' byte per normalized rune, marking
// the characters that were uppercase before case folding (SubtitleDoc CaseMask).
func NormalizeWithCase(s string) (string, string) {
	return normalizeMasked(s)
}

func normalizeMasked(s string) (string, string) {
	// Curly quotes become straight quotes first; only then are straight quotes
	// treated as pause punctuation when adjacent to CJK (§5.1).
	runes := []rune(s)
	for i, r := range runes {
		switch r {
		case '“', '”':
			runes[i] = '"'
		case '‘', '’':
			runes[i] = rune(39)
		}
	}
	// Punctuation is classified on the pre-NFKC text: NFKC turns the fullwidth
	// comma into an ASCII one, which would then be kept next to Latin letters.
	spaced := make([]rune, 0, len(runes))
	for i, r := range runes {
		if isPunctAt(runes, i, r) {
			spaced = append(spaced, ' ')
			continue
		}
		spaced = append(spaced, r)
	}
	s = norm.NFKC.String(string(spaced))

	out := make([]rune, 0, len(s))
	mask := make([]byte, 0, len(s))
	for _, r := range []rune(s) {
		up := byte('0')
		if unicode.IsUpper(r) {
			up = '1'
		}
		r = unicode.ToLower(r)
		if m, ok := tsMap[r]; ok {
			r = m
		}
		switch r {
		case '“', '”':
			r = '"'
		case '‘', '’':
			r = '\''
		}
		out = append(out, r)
		mask = append(mask, up)
	}

	// Whitespace: drop it when either neighbour is CJK, otherwise collapse to a
	// single space (DESIGN_v2 §5.1).
	compact := make([]rune, 0, len(out))
	cmask := make([]byte, 0, len(mask))
	for i, r := range out {
		if r != ' ' {
			compact = append(compact, r)
			cmask = append(cmask, mask[i])
			continue
		}
		prev := prevNonSpace(out, i)
		next := nextNonSpace(out, i)
		if prev < 0 || next < 0 {
			continue
		}
		if isCJK(out[prev]) || isCJK(out[next]) {
			continue
		}
		if len(compact) > 0 && compact[len(compact)-1] == ' ' {
			continue
		}
		compact = append(compact, ' ')
		cmask = append(cmask, '0')
	}
	start, end := 0, len(compact)
	for start < end && compact[start] == ' ' {
		start++
	}
	for end > start && compact[end-1] == ' ' {
		end--
	}
	return string(compact[start:end]), string(cmask[start:end])
}

// isPunctAt turns CJK punctuation into whitespace always, and ASCII pause marks
// only when next to a CJK character, so C++, C#, Node.js and 3.14 survive.
func isPunctAt(runes []rune, i int, r rune) bool {
	switch r {
	case '。', '，', '、', '；', '：', '！', '？', '…', '—', '「', '」', '『', '』',
		'（', '）', '《', '》', '【', '】', '〈', '〉', '·', '～':
		return true
	}
	switch r {
	case ',', '.', ';', ':', '!', '?', '"', '\'', '(', ')', '[', ']', '{', '}':
		return adjacentCJK(runes, i)
	}
	return false
}

func adjacentCJK(runes []rune, i int) bool {
	if i > 0 && isCJK(runes[i-1]) {
		return true
	}
	if i+1 < len(runes) && isCJK(runes[i+1]) {
		return true
	}
	return false
}

func prevNonSpace(runes []rune, i int) int {
	for j := i - 1; j >= 0; j-- {
		if runes[j] != ' ' {
			return j
		}
	}
	return -1
}

func nextNonSpace(runes []rune, i int) int {
	for j := i + 1; j < len(runes); j++ {
		if runes[j] != ' ' {
			return j
		}
	}
	return -1
}

func isCJK(r rune) bool {
	switch {
	case r >= 0x4E00 && r <= 0x9FFF,
		r >= 0x3400 && r <= 0x4DBF,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0x3040 && r <= 0x30FF,
		r >= 0xAC00 && r <= 0xD7AF:
		return true
	}
	return false
}
