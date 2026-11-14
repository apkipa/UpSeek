package media

import (
	"errors"
	"os"
	"os/exec"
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

func TestRemuxOpusWebMToMKAAndFallback(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI not installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "input.webm")
	cmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "libopus", src,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg synthetic opus generation unavailable: %v (%s)", err, out)
	}

	mka := filepath.Join(dir, "audio.mka")
	if err := RemuxAudio(src, mka); err != nil {
		t.Fatalf("RemuxAudio(.webm -> .mka): %v", err)
	}
	if info, err := Probe(mka); err != nil || info.DurationSec <= 0 {
		t.Fatalf("Probe(.mka) = (%+v, %v)", info, err)
	}

	seg := filepath.Join(dir, "seg_0.mka")
	if err := RemuxSegment(mka, seg, 0, 1000); err != nil {
		t.Fatalf("RemuxSegment(.mka -> .mka): %v", err)
	}

	// Unknown container extension (.m4s) falls back to matroska instead of failing.
	m4s := filepath.Join(dir, "audio.m4s")
	if err := RemuxAudio(src, m4s); err != nil {
		t.Fatalf("RemuxAudio(.webm -> .m4s fallback): %v", err)
	}
}
