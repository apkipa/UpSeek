package search

import (
	"sort"
	"strings"
	"unicode/utf8"

	"upseek/internal/subtitle"
)

// CurrentNormVersion is the subtitle normalization & Elasticsearch index layout
// version; bumping it switches to upseek_{video_meta,subtitle_track}_v{N} and
// namespaces immutable direct-key Redis subtitle caches.
const CurrentNormVersion = 2

// silenceBreakMs is the pause threshold (2.0s) above which adjacent cues are
// separated by '\x00' so unrelated sentences across long silences do not fuse
// into phantom CJK words or multi-minute windows (DESIGN_v2 §4.2.3).
const silenceBreakMs = 2000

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
	VideoItemID uint64             `json:"video_item_id"`
	Track       string             `json:"track"`
	Key         string             `json:"key,omitempty"`
	NormSeq     string             `json:"norm_seq"`
	Anchors     []Anchor           `json:"anchors"`
	Segments    []subtitle.Segment `json:"segments"`
}

// BuildDoc stabilizes cue order by StartMs, normalizes each cue, and records
// anchors. Cues that normalize to nothing (pure punctuation or whitespace)
// contribute no anchor.
func BuildDoc(videoID uint64, track string, segs []subtitle.Segment) Doc {
	ordered := ensureSortedSegments(segs)

	var (
		b         strings.Builder
		anchors   = make([]Anchor, 0, len(ordered))
		pos       int
		last      rune
		prevEndMs int64
		prevSpk   string
		have      bool
	)

	for idx, s := range ordered {
		text := Normalize(s.Text)
		if text == "" {
			continue
		}
		first, _ := utf8.DecodeRuneInString(text)
		if have {
			dt := s.StartMs - prevEndMs
			speakerBreak := prevSpk != "" && s.Spk != "" && s.Spk != prevSpk
			switch {
			case dt > silenceBreakMs:
				pad := min(gapMax+1, max(1, int(dt/250)))
				for range pad {
					b.WriteByte(0)
				}
				pos += pad
			case speakerBreak:
				b.WriteByte(0)
				pos++
			case !isCJK(last) && !isCJK(first):
				b.WriteByte(' ')
				pos++
			}
		}
		start := pos
		b.WriteString(text)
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
		prevEndMs = max(s.EndMs, s.StartMs)
		prevSpk = s.Spk
		have = true
	}

	return Doc{
		VideoItemID: videoID,
		Track:       track,
		NormSeq:     b.String(),
		Anchors:     anchors,
		Segments:    ordered,
	}
}

func ensureSortedSegments(segs []subtitle.Segment) []subtitle.Segment {
	for i := 1; i < len(segs); i++ {
		if segs[i].StartMs < segs[i-1].StartMs {
			cp := make([]subtitle.Segment, len(segs))
			copy(cp, segs)
			sort.SliceStable(cp, func(a, b int) bool {
				return cp[a].StartMs < cp[b].StartMs
			})
			return cp
		}
	}
	return segs
}
