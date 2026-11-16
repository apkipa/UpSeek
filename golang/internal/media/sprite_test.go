package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestExtractSpriteFramesRealSample(t *testing.T) {
	path := os.Getenv("UPSEEK_TEST_VIDEO")
	if path == "" {
		t.Skip("set UPSEEK_TEST_VIDEO")
	}
	t0 := time.Now()
	frames, dur, err := ExtractSpriteFrames(path, 320, 180, 5.0, 1800, 0, nil)
	if err != nil {
		t.Fatalf("ExtractSpriteFrames: %v", err)
	}
	if len(frames) == 0 || dur <= 0 {
		t.Fatalf("unexpected empty extraction: frames=%d dur=%.2f", len(frames), dur)
	}
	for i := 1; i < len(frames); i++ {
		if frames[i].TS <= frames[i-1].TS {
			t.Fatalf("non-increasing ts at %d: %.2f <= %.2f", i, frames[i].TS, frames[i-1].TS)
		}
	}
	t.Logf("extracted %d sprite frames over %.1fs video in %s (first=%.2fs, last=%.2fs)",
		len(frames), dur, time.Since(t0), frames[0].TS, frames[len(frames)-1].TS)
}

func TestFitContainEven(t *testing.T) {
	w, h := fitContainEven(1920, 1080, 320, 180)
	if w != 320 || h != 180 {
		t.Fatalf("16:9 -> %dx%d, want 320x180", w, h)
	}
	vw, vh := fitContainEven(360, 640, 320, 180)
	if vh != 180 || vw >= 320 || vw%2 != 0 {
		t.Fatalf("9:16 -> %dx%d, want <=102x180 even", vw, vh)
	}
}

func TestExtractSpriteFramesNormalAndSparseGOP(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found in PATH")
	}

	dir := t.TempDir()
	// 1. 12s 16:9 clip with 2s GOP (keyframes at 0, 2, 4, 6, 8, 10s).
	clipNormal := filepath.Join(dir, "normal.mp4")
	cmd1 := exec.Command(ffmpeg, "-y", "-f", "lavfi", "-i", "testsrc=duration=12:size=320x180:rate=10",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "20", "-keyint_min", "20", clipNormal)
	if out, cerr := cmd1.CombinedOutput(); cerr != nil {
		t.Skipf("ffmpeg libx264 unavailable: %v (%s)", cerr, string(out))
	}

	frames, dur, err := ExtractSpriteFrames(clipNormal, 320, 180, 5.0, 1800, 0, nil)
	if err != nil {
		t.Fatalf("ExtractSpriteFrames normal: %v", err)
	}
	if dur < 11.5 || len(frames) != 3 {
		t.Fatalf("normal 12s @ 5s: dur=%.2f frames=%d, want 3 frames (~0s, ~4-5s, ~10s)", dur, len(frames))
	}
	for i := 1; i < len(frames); i++ {
		if frames[i].TS <= frames[i-1].TS {
			t.Fatalf("non-increasing timestamps: %v", frames)
		}
	}

	// 2. 11s vertical 9:16 clip with a SINGLE keyframe (GOP=250) to verify sparse-GOP forward decode.
	clipSparse := filepath.Join(dir, "sparse_vertical.mp4")
	cmd2 := exec.Command(ffmpeg, "-y", "-f", "lavfi", "-i", "testsrc=duration=11:size=180x320:rate=10",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "250", clipSparse)
	if out, cerr := cmd2.CombinedOutput(); cerr != nil {
		t.Fatalf("ffmpeg sparse: %v (%s)", cerr, string(out))
	}

	vFrames, _, err := ExtractSpriteFrames(clipSparse, 320, 180, 5.0, 1800, 0, nil)
	if err != nil {
		t.Fatalf("ExtractSpriteFrames sparse: %v", err)
	}
	if len(vFrames) != 3 {
		t.Fatalf("sparse 11s @ 5s: got %d frames, want 3", len(vFrames))
	}
	if vFrames[1].TS < 4.5 || vFrames[2].TS < 9.5 {
		t.Fatalf("sparse GOP should advance instead of duplicating frame 0: %.2f, %.2f, %.2f",
			vFrames[0].TS, vFrames[1].TS, vFrames[2].TS)
	}
	if len(vFrames[0].RGB) != 320*180*3 {
		t.Fatalf("tile RGB len = %d, want %d", len(vFrames[0].RGB), 320*180*3)
	}
}
