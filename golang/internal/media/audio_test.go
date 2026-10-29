package media

import (
	"os"
	"path/filepath"
	"testing"
)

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
