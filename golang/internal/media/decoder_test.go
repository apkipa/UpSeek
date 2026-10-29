package media

import (
	"os"
	"testing"
)

func TestProbeAndDecode(t *testing.T) {
	path := os.Getenv("UPSEEK_TEST_VIDEO")
	if path == "" {
		t.Skip("set UPSEEK_TEST_VIDEO")
	}
	info, err := Probe(path)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.DurationSec <= 0 || info.Width == 0 {
		t.Fatalf("bad info: %+v", info)
	}

	d, err := OpenDecoder(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	var (
		frames int
		lastTS float64
		prev   []byte
		maxMAD float64
	)
	for {
		ts, gray, ok, err := d.Next()
		if err != nil {
			t.Fatalf("next: %v", err)
		}
		if !ok {
			break
		}
		if len(gray) != graySize*graySize {
			t.Fatalf("gray size %d", len(gray))
		}
		if frames > 0 && ts < lastTS {
			t.Fatalf("non monotonic ts %.3f < %.3f", ts, lastTS)
		}
		if prev != nil {
			var sum float64
			for i := range gray {
				d := float64(gray[i]) - float64(prev[i])
				if d < 0 {
					d = -d
				}
				sum += d
			}
			if m := sum / float64(len(gray)); m > maxMAD {
				maxMAD = m
			}
		}
		prev = gray
		lastTS = ts
		frames++
	}
	if frames == 0 {
		t.Fatal("no frames decoded")
	}

	rgb, err := d.RGB(640, 360)
	if err != nil {
		t.Fatalf("rgb: %v", err)
	}
	if len(rgb) != 640*360*3 {
		t.Fatalf("rgb size %d", len(rgb))
	}
	t.Logf("duration=%.2fs %dx%d frames=%d lastTS=%.2f maxMAD=%.1f rgb=%d bytes",
		info.DurationSec, info.Width, info.Height, frames, lastTS, maxMAD, len(rgb))
}
