package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

type recordingEmbedder struct {
	dim   int
	image string
	text  string
}

func (r *recordingEmbedder) Dimension() int { return r.dim }

func (r *recordingEmbedder) EmbedImages(context.Context, []string) ([][]float32, error) {
	return nil, nil
}

func (r *recordingEmbedder) EmbedText(_ context.Context, text string) ([]float32, error) {
	r.text = text
	return []float32{1}, nil
}

func (r *recordingEmbedder) EmbedImage(_ context.Context, image, instruction string) ([]float32, error) {
	r.image, r.text = image, instruction
	return []float32{1}, nil
}

func TestEmbeddingInstructionPerInputShape(t *testing.T) {
	cases := []struct {
		name      string
		image     string
		text      string
		wantImage bool
		want      string
	}{
		{"text only", "", "一只猫", false, textInstruction + "一只猫"},
		{"image only", "data:image/png;base64,AA==", "", true, imageInstruction},
		{"image and text", "data:image/png;base64,AA==", "一只猫", true, imageTextInstruction + "一只猫"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingEmbedder{dim: 2048}
			svc := NewVisualService(nil, nil, nil, nil, nil, 10)
			if _, err := svc.cachedEmbedding(context.Background(), "key", rec, tc.image, tc.text); err != nil {
				t.Fatalf("cachedEmbedding: %v", err)
			}
			if rec.text != tc.want {
				t.Fatalf("instruction = %q, want %q", rec.text, tc.want)
			}
			if tc.wantImage != (rec.image != "") {
				t.Fatalf("image passthrough = %v, want %v", rec.image != "", tc.wantImage)
			}
		})
	}
}

func TestQueryDigestMatchesDesign(t *testing.T) {
	img := []byte("frame-bytes")
	if got, want := queryDigest(nil, "一只猫"), hexSum([]byte("一只猫")); got != want {
		t.Fatalf("text digest = %s, want %s", got, want)
	}
	if got, want := queryDigest(img, ""), hexSum(img); got != want {
		t.Fatalf("image digest = %s, want %s", got, want)
	}
	if got, want := queryDigest(img, "一只猫"), hexSum(append(append([]byte{}, img...), []byte("一只猫")...)); got != want {
		t.Fatalf("fused digest = %s, want %s", got, want)
	}
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestDecodeQueryImageAcceptsDataURIAndRejectsGarbage(t *testing.T) {
	raw := []byte("hello")
	encoded := "data:image/png;base64,aGVsbG8="
	got, err := decodeQueryImage(encoded)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("decode = %q, %v", got, err)
	}
	if _, err := decodeQueryImage("data:image/png;base64,***"); err == nil {
		t.Fatal("expected an error for garbage base64")
	}
	if _, err := decodeQueryImage("data:text/plain,hello"); err == nil {
		t.Fatal("expected an error for a non-base64 data URI")
	}
}

func TestPrepareQueryImageCapsLongSide(t *testing.T) {
	wide := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	for y := 0; y < 720; y++ {
		for x := 0; x < 1280; x++ {
			wide.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, wide); err != nil {
		t.Fatalf("png: %v", err)
	}
	uri, err := prepareQueryImage(buf.Bytes())
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !strings.HasPrefix(uri, "data:image/jpeg;base64,") {
		t.Fatalf("unexpected prefix %q", uri[:32])
	}
	decoded, err := decodeQueryImage(uri)
	if err != nil {
		t.Fatalf("decode prepared: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(decoded))
	if err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if format != "jpeg" || cfg.Width != 640 || cfg.Height != 360 {
		t.Fatalf("got %s %dx%d", format, cfg.Width, cfg.Height)
	}
}

func TestPageBounds(t *testing.T) {
	cases := []struct {
		total, page, start, end int
	}{
		{45, 1, 0, 20},
		{45, 3, 40, 45},
		{45, 4, 0, 0},
		{5, 2, 0, 0},
		{1000, 50, 980, 1000},
		{1000, 51, 0, 0},
		{0, 1, 0, 0},
	}
	for _, tc := range cases {
		start, end := pageBounds(tc.total, tc.page)
		if start != tc.start || end != tc.end {
			t.Fatalf("pageBounds(%d,%d) = %d,%d want %d,%d", tc.total, tc.page, start, end, tc.start, tc.end)
		}
	}
}

func TestResolveVisualMinScore(t *testing.T) {
	half := 0.5
	zero := 0.0
	negative := -0.2
	tooHigh := 1.4
	cases := []struct {
		name     string
		req      *float64
		fallback float64
		want     float64
	}{
		{"use configured default", nil, 0.55, 0.55},
		{"request override", &half, 0.55, 0.5},
		{"explicit zero disables", &zero, 0.55, 0},
		{"clamp low", &negative, 0.55, 0},
		{"clamp high", &tooHigh, 0.55, 1},
	}
	for _, tc := range cases {
		if got := resolveVisualMinScore(tc.req, tc.fallback); got != tc.want {
			t.Fatalf("%s: resolveVisualMinScore = %v, want %v", tc.name, got, tc.want)
		}
	}
}
