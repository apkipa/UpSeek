package media

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// TestWriteWAVHeader covers the success path: the header goes into a real file
// and the function must report no error, which is what an unconditional
// fmt.Errorf("...: %w", err) would break.
func TestWriteWAVHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.wav")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	const samples = 16000
	if err := writeWAVHeader(f, samples); err != nil {
		t.Fatalf("writeWAVHeader: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 44 {
		t.Fatalf("header %d bytes, want 44", len(raw))
	}
	if string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" || string(raw[36:40]) != "data" {
		t.Fatalf("bad magic: %q", raw[:4])
	}
	if got := binary.LittleEndian.Uint32(raw[24:28]); got != audioSampleRate {
		t.Fatalf("sample rate %d, want %d", got, audioSampleRate)
	}
	if got := binary.LittleEndian.Uint32(raw[40:44]); got != samples*2 {
		t.Fatalf("data length %d, want %d", got, samples*2)
	}
}

func TestExtractAudio(t *testing.T) {
	path := os.Getenv("UPSEEK_TEST_VIDEO")
	if path == "" {
		t.Skip("set UPSEEK_TEST_VIDEO")
	}
	out := filepath.Join(t.TempDir(), "a.wav")
	sec, err := ExtractAudio(path, out)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(sec * 16000 * 2)
	if got := st.Size() - 44; got != want {
		t.Fatalf("pcm bytes %d, want %d", got, want)
	}
	if sec < 1 {
		t.Fatalf("duration %.2f", sec)
	}
	t.Logf("wav %.2fs, %d bytes", sec, st.Size())
}
