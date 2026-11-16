package media

import (
	"bytes"
	"os"
	"testing"
)

func TestFoldRendersAnchorFrame(t *testing.T) {
	path := os.Getenv("UPSEEK_FOLD_SAMPLE")
	if path == "" {
		t.Skip("UPSEEK_FOLD_SAMPLE not set")
	}
	var first []byte
	frames, info, err := Fold(path, DefaultFold, func(seq int, _ Info, render func(w, h int) ([]byte, error)) error {
		rgb, err := render(64, 64)
		if err != nil {
			return err
		}
		if seq == 0 {
			first = append([]byte{}, rgb...)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("fold: %v", err)
	}
	if len(frames) == 0 || first == nil {
		t.Fatal("no anchors rendered")
	}
	if info.DecodedFrames < len(frames) {
		t.Fatalf("DecodedFrames=%d < anchors=%d", info.DecodedFrames, len(frames))
	}
	for i := 1; i < len(frames); i++ {
		if frames[i].StartSec < frames[i-1].StartSec {
			t.Fatalf("timestamps not monotonic at %d", i)
		}
	}

	d, err := OpenDecoder(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, _, ok, err := d.Next(); err != nil || !ok {
		t.Fatalf("decode first frame: %v", err)
	}
	rgb, err := d.RGB(64, 64)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, rgb) {
		t.Fatal("first rendered anchor is not the first decoded frame")
	}
}
