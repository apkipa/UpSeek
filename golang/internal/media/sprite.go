package media

import (
	"errors"
	"math"
)

// ErrExtractCancelled signals cooperative cancellation during sprite extraction.
var ErrExtractCancelled = errors.New("media: sprite extraction cancelled")

// SpriteFrame is one aspect-preserved RGB24 tile captured at presentation time TS.
type SpriteFrame struct {
	TS  float64
	RGB []byte
}

// ExtractSpriteFrames samples up to maxFrames aspect-preserved boxW x boxH RGB24
// frames using continuous interval step = max(minIntervalSec, duration / maxFrames).
// It seeks backward to GOP keyframes whenever targets jump ahead and falls back
// to sequential forward decode within a sparse GOP so frames are never duplicated.
func ExtractSpriteFrames(
	path string,
	boxW, boxH int,
	minIntervalSec float64,
	maxFrames int,
	hintDurationSec float64,
	isCancelled func() bool,
) ([]SpriteFrame, float64, error) {
	if boxW < 2 || boxH < 2 {
		return nil, 0, errors.New("media: invalid sprite tile dimensions")
	}
	if minIntervalSec < 1 {
		minIntervalSec = 1
	}
	if maxFrames < 1 {
		maxFrames = 1
	}

	d, err := OpenDecoder(path)
	if err != nil {
		return nil, 0, err
	}
	defer d.Close()

	info := d.Info()
	dur := info.DurationSec
	if dur <= 0 && hintDurationSec > 0 {
		dur = hintDurationSec
	}

	fitW, fitH := fitContainEven(info.Width, info.Height, boxW, boxH)

	// Container has no duration metadata and caller has no hint: walk forward sequentially.
	if dur <= 0 {
		return extractSequentialUnknownDuration(d, boxW, boxH, fitW, fitH, minIntervalSec, maxFrames, isCancelled)
	}

	step := math.Max(minIntervalSec, dur/float64(maxFrames))
	targets := make([]float64, 0, min(maxFrames, int(dur/step)+2))
	for k := 0; k < maxFrames; k++ {
		t := float64(k) * step
		if k > 0 && t >= dur-0.1 {
			break
		}
		targets = append(targets, t)
	}

	out := make([]SpriteFrame, 0, len(targets))
	curTS := -1e9
	lastCapturedTS := -1e9
	noSeekUntil := -1e9
	seekBackoff := 0.0
	decodedFrames := 0

	for k, target := range targets {
		if k > 0 && isCancelled != nil && isCancelled() {
			return nil, dur, ErrExtractCancelled
		}

		// Jump via backward keyframe seek when target is meaningfully ahead of the cursor
		// and we are past any sparse-GOP backoff horizon.
		if k > 0 && target >= noSeekUntil && target-curTS >= 2.5 {
			prevCurTS := curTS
			if serr := d.Seek(target); serr == nil {
				ts, ok, derr := d.NextTS()
				if derr != nil {
					return out, dur, derr
				}
				if !ok {
					break
				}
				decodedFrames++
				curTS = ts
				if ts <= prevCurTS+0.05 {
					// Sparse/single GOP: backward seek rewound to or behind our previous
					// position. Exponentially extend noSeekUntil so total rewind work across
					// any GOP stays O(N) instead of O(N^2).
					rewind := math.Max(0.0, prevCurTS-ts)
					seekBackoff = math.Max(seekBackoff*2, math.Max(step*2, rewind*2))
					noSeekUntil = math.Max(target, prevCurTS) + seekBackoff
				} else {
					seekBackoff = 0
					noSeekUntil = -1e9
				}
				// Accept the landed IDR keyframe directly when it advances past the
				// previous sample and sits within a bounded window around target.
				if ts > lastCapturedTS+0.45*step && ts <= target+0.45*step && target-ts <= math.Max(3.5, 0.6*step) {
					tile, rerr := renderContainedTile(d, fitW, fitH, boxW, boxH)
					if rerr != nil {
						return out, dur, rerr
					}
					out = append(out, SpriteFrame{TS: roundSec2(max(0.0, ts)), RGB: tile})
					lastCapturedTS = ts
					continue
				}
			}
		}

		// Either target is nearby or backward seek landed on an earlier keyframe
		// of a sparse GOP: decode forward until reaching target.
		eof := false
		for curTS < target-0.04 {
			if decodedFrames > 0 && decodedFrames%128 == 0 && isCancelled != nil && isCancelled() {
				return nil, dur, ErrExtractCancelled
			}
			ts, ok, derr := d.NextTS()
			if derr != nil {
				return out, dur, derr
			}
			if !ok {
				eof = true
				break
			}
			decodedFrames++
			curTS = ts
		}
		if eof {
			// Still capture the final decoded frame if nothing was captured yet.
			if len(out) == 0 && curTS > -1e8 {
				tile, rerr := renderContainedTile(d, fitW, fitH, boxW, boxH)
				if rerr != nil {
					return out, dur, rerr
				}
				out = append(out, SpriteFrame{TS: roundSec2(max(0.0, curTS)), RGB: tile})
			}
			break
		}
		if len(out) == 0 || curTS > lastCapturedTS+0.08 {
			tile, rerr := renderContainedTile(d, fitW, fitH, boxW, boxH)
			if rerr != nil {
				return out, dur, rerr
			}
			out = append(out, SpriteFrame{TS: roundSec2(max(0.0, curTS)), RGB: tile})
			lastCapturedTS = curTS
		}
	}

	if curTS > dur {
		dur = curTS
	}
	return out, dur, nil
}

func extractSequentialUnknownDuration(
	d *Decoder,
	boxW, boxH, fitW, fitH int,
	step float64,
	maxFrames int,
	isCancelled func() bool,
) ([]SpriteFrame, float64, error) {
	var (
		out    []SpriteFrame
		nextTS float64
		maxTS  float64
		seen   int
	)
	for len(out) < maxFrames {
		if seen > 0 && seen%128 == 0 && isCancelled != nil && isCancelled() {
			return nil, maxTS, ErrExtractCancelled
		}
		ts, ok, err := d.NextTS()
		if err != nil {
			return out, maxTS, err
		}
		if !ok {
			break
		}
		seen++
		if ts > maxTS {
			maxTS = ts
		}
		if len(out) == 0 || ts >= nextTS-0.04 {
			tile, rerr := renderContainedTile(d, fitW, fitH, boxW, boxH)
			if rerr != nil {
				return out, maxTS, rerr
			}
			out = append(out, SpriteFrame{TS: roundSec2(max(0.0, ts)), RGB: tile})
			nextTS = max(nextTS+step, ts+0.5*step)
		}
	}
	return out, maxTS, nil
}

func renderContainedTile(d *Decoder, fitW, fitH, boxW, boxH int) ([]byte, error) {
	scaled, err := d.RGB(fitW, fitH)
	if err != nil {
		return nil, err
	}
	if fitW == boxW && fitH == boxH {
		return scaled, nil
	}
	canvas := make([]byte, boxW*boxH*3)
	// Subtle dark neutral letterbox/pillarbox (#121214) so 9:16 or 4:3 frames never stretch.
	for i := 0; i+2 < len(canvas); i += 3 {
		canvas[i] = 0x12
		canvas[i+1] = 0x12
		canvas[i+2] = 0x14
	}
	offX := (boxW - fitW) / 2
	offY := (boxH - fitH) / 2
	for y := 0; y < fitH; y++ {
		srcOff := y * fitW * 3
		dstOff := ((offY+y)*boxW + offX) * 3
		copy(canvas[dstOff:dstOff+fitW*3], scaled[srcOff:srcOff+fitW*3])
	}
	return canvas, nil
}

func fitContainEven(srcW, srcH, boxW, boxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		return evenMin2(boxW), evenMin2(boxH)
	}
	scaleX := float64(boxW) / float64(srcW)
	scaleY := float64(boxH) / float64(srcH)
	scale := math.Min(scaleX, scaleY)
	w := evenMin2(int(math.Round(float64(srcW) * scale)))
	h := evenMin2(int(math.Round(float64(srcH) * scale)))
	if w > boxW {
		w = evenMin2(boxW)
	}
	if h > boxH {
		h = evenMin2(boxH)
	}
	return w, h
}

func evenMin2(v int) int {
	if v < 2 {
		return 2
	}
	if v%2 != 0 {
		return v - 1
	}
	return v
}

func roundSec2(v float64) float64 {
	return math.Round(v*100) / 100
}
