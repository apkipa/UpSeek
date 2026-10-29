package search

import (
	"strings"
	"unicode/utf8"
)

// Segment is one subtitle cue as stored under content/{id}/{track}.{ver}.json.
type Segment struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Spk     string `json:"spk"`
	Text    string `json:"text"`
}

// Anchor maps a normalized codepoint range back to its original subtitle cue.
type Anchor struct {
	SeqStart int    `json:"seq_start"`
	SeqEnd   int    `json:"seq_end"`
	SegIdx   int    `json:"seg_idx"`
	StartMs  int64  `json:"start_ms"`
	EndMs    int64  `json:"end_ms"`
	Spk      string `json:"spk"`
}

// Doc is the cached SubtitleDoc from DESIGN_v2 §4.2.3.
type Doc struct {
	VideoItemID uint64    `json:"video_item_id"`
	Track       string    `json:"track"`
	NormSeq     string    `json:"norm_seq"`
	CaseMask    string    `json:"case_mask"`
	Anchors     []Anchor  `json:"anchors"`
	Segments    []Segment `json:"segments"`
}

// BuildDoc normalizes each cue and records the anchors. Cues that normalize to
// nothing (pure punctuation or whitespace) contribute no anchor.
func BuildDoc(videoID uint64, track string, segs []Segment) Doc {
	var (
		b       strings.Builder
		anchors = make([]Anchor, 0, len(segs))
		mask    strings.Builder
		pos     int
		last    rune
		have    bool
	)

	for idx, s := range segs {
		text, caseMask := NormalizeWithCase(s.Text)
		if text == "" {
			continue
		}
		first, _ := utf8.DecodeRuneInString(text)
		if have && !isCJK(last) && !isCJK(first) {
			b.WriteByte(' ')
			mask.WriteByte('0')
			pos++
		}
		start := pos
		b.WriteString(text)
		mask.WriteString(caseMask)
		pos += utf8.RuneCountInString(text)

		anchors = append(anchors, Anchor{
			SeqStart: start,
			SeqEnd:   pos,
			SegIdx:   idx,
			StartMs:  s.StartMs,
			EndMs:    s.EndMs,
			Spk:      s.Spk,
		})
		last, _ = utf8.DecodeLastRuneInString(text)
		have = true
	}

	return Doc{VideoItemID: videoID, Track: track, NormSeq: b.String(), CaseMask: mask.String(), Anchors: anchors, Segments: segs}
}
