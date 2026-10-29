package media

import (
	"fmt"
)

// FoldOptions mirrors DESIGN_v2 §4.1: only pixel-identical stills are folded.
type FoldOptions struct {
	MADThreshold float64
	MaxGapSec    float64
	MaxSpanSec   float64
}

var DefaultFold = FoldOptions{MADThreshold: 3.0, MaxGapSec: 10.0, MaxSpanSec: 5.0}

// Frame is one surviving anchor frame.
type Frame struct {
	Seq      int
	StartSec float64
	EndSec   float64
}

// Fold decodes every frame, folds static runs and returns the surviving
// anchors. visit is called once per surviving frame so the caller can render
// and persist it before the decoder moves on.
func Fold(path string, opts FoldOptions, visit func(seq int, render func(w, h int) ([]byte, error)) error) ([]Frame, Info, error) {
	info, err := Probe(path)
	if err != nil {
		return nil, Info{}, err
	}
	d, err := OpenDecoder(path)
	if err != nil {
		return nil, Info{}, err
	}
	defer d.Close()

	var (
		out  []Frame
		cur  Frame
		have bool
	)
	// The decoder hands back a borrowed 64x64 view, so only anchor pixels are
	// copied here; folded frames do not allocate (§4.1).
	anchor := make([]byte, graySize*graySize)
	// The anchor is rendered while its frame is still the decoder's current
	// frame; finalize only closes its time window.
	start := func(seq int, ts float64) error {
		// EndSec starts at StartSec so an anchor whose first frame is at t=0 is
		// still capped by MaxSpanSec before the next anchor arrives.
		cur = Frame{Seq: seq, StartSec: ts, EndSec: ts}
		if err := visit(cur.Seq, d.RGB); err != nil {
			return err
		}
		have = true
		return nil
	}
	finalize := func(end float64) {
		if !have {
			return
		}
		// A run with no folded frame keeps only its initial MaxSpanSec window;
		// once a frame was folded the anchor explicitly extends to the next one.
		if cur.EndSec <= cur.StartSec {
			if cap := cur.StartSec + opts.MaxSpanSec; cap < end {
				end = cap
			}
		}
		cur.EndSec = end
		if cur.EndSec < cur.StartSec {
			cur.EndSec = cur.StartSec
		}
		out = append(out, cur)
	}

	for {
		ts, gray, ok, err := d.Next()
		if err != nil {
			return nil, info, err
		}
		if !ok {
			break
		}
		if !have {
			copy(anchor, gray)
			if err := start(0, ts); err != nil {
				return nil, info, err
			}
			continue
		}

		if mad(gray, anchor) <= opts.MADThreshold && ts-cur.StartSec <= opts.MaxGapSec {
			// Fold: the anchor keeps running, its window extends to this frame.
			if ts > cur.EndSec {
				cur.EndSec = ts
			}
			continue
		}

		finalize(ts)
		copy(anchor, gray)
		if err := start(len(out), ts); err != nil {
			return nil, info, err
		}
	}

	finalize(info.DurationSec)
	return out, info, nil
}

func mad(a, b []byte) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 1e9
	}
	var sum float64
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	return sum / float64(len(a))
}

func (f Frame) String() string {
	return fmt.Sprintf("%d@[%.2f,%.2f]", f.Seq, f.StartSec, f.EndSec)
}
