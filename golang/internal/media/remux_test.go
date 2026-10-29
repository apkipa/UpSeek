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
	st, err := os.Stat(out)
	if err != nil || st.Size() == 0 {
		t.Fatalf("output missing: %v", err)
	}
	// The copied track must decode, which also proves the container is valid.
	if _, err := ExtractAudio(out, filepath.Join(t.TempDir(), "check.wav")); err != nil {
		t.Fatalf("decode remuxed audio: %v", err)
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
	dur, err := ExtractAudio(out, filepath.Join(t.TempDir(), "check.wav"))
	if err != nil {
		t.Fatalf("decode segment: %v", err)
	}
	if dur < 2.5 || dur > 6.5 {
		t.Fatalf("segment duration %.2fs, want ~4s", dur)
	}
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
