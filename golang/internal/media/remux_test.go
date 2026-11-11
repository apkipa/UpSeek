package media

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// UPSEEK_MEDIA_SAMPLE points at a local clip; the repository keeps media out of
// git, so the test skips without it.
func TestRemuxAudioStreamCopy(t *testing.T) {
	sample := os.Getenv("UPSEEK_MEDIA_SAMPLE")
	if sample == "" {
		t.Skip("UPSEEK_MEDIA_SAMPLE not set")
	}
	out := filepath.Join(t.TempDir(), "audio.mp4")
	if err := RemuxAudio(sample, out); err != nil {
		if errors.Is(err, ErrNoAudio) {
			t.Skip("sample has no audio track")
		}
		t.Fatalf("remux: %v", err)
	}
	// A positive container duration means the muxer wrote a complete trailer, so
	// the copied track is a valid file rather than a truncated one.
	info, err := Probe(out)
	if err != nil {
		t.Fatalf("probe remuxed audio: %v", err)
	}
	if info.DurationSec <= 0 {
		t.Fatalf("remuxed audio duration %.3fs", info.DurationSec)
	}
}

func TestRemuxSegment(t *testing.T) {
	sample := os.Getenv("UPSEEK_AUDIO_SAMPLE")
	if sample == "" {
		t.Skip("UPSEEK_AUDIO_SAMPLE not set")
	}
	out := filepath.Join(t.TempDir(), "seg.mp4")
	if err := RemuxSegment(sample, out, 1000, 5000); err != nil {
		t.Fatalf("remux segment: %v", err)
	}
	info, err := Probe(out)
	if err != nil {
		t.Fatalf("probe segment: %v", err)
	}
	if info.DurationSec < 2.5 || info.DurationSec > 6.5 {
		t.Fatalf("segment duration %.2fs, want ~4s", info.DurationSec)
	}
	t.Logf("segment duration %.2fs", info.DurationSec)
}

func TestRemuxSegmentNoAudio(t *testing.T) {
	sample := os.Getenv("UPSEEK_NOAUDIO_SAMPLE")
	if sample == "" {
		t.Skip("UPSEEK_NOAUDIO_SAMPLE not set")
	}
	err := RemuxSegment(sample, filepath.Join(t.TempDir(), "seg.mp4"), 0, 1000)
	if !errors.Is(err, ErrNoAudio) {
		t.Fatalf("want ErrNoAudio, got %v", err)
	}
}
