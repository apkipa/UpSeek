package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"upseek/internal/infer"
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
		prompts   VisualPrompts
		image     string
		text      string
		wantImage bool
		want      string
	}{
		{"text only", DefaultVisualPrompts, "", "一只猫", false, "Find the video frame that matches this description: 一只猫"},
		{"image only", DefaultVisualPrompts, "data:image/png;base64,AA==", "", true, infer.DocumentInstruction},
		{"image and text", DefaultVisualPrompts, "data:image/png;base64,AA==", "一只猫", true, "Select the video frame that aligns with the given text and image: 一只猫"},
		{"empty prompts text only", VisualPrompts{}, "", "一只猫", false, "一只猫"},
		{"empty prompts image only", VisualPrompts{}, "data:image/png;base64,AA==", "", true, ""},
		{"empty prompts image and text", VisualPrompts{}, "data:image/png;base64,AA==", "一只猫", true, "一只猫"},
		{"custom text prompt joins with single space", VisualPrompts{Text: "  Search:  "}, "", "一只猫", false, "Search: 一只猫"},
		{"custom prompts join with single space", VisualPrompts{Text: "  Search:  ", ImageText: "Match crop:"}, "data:image/png;base64,AA==", "一只猫", true, "Match crop: 一只猫"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingEmbedder{dim: 2048}
			svc := NewVisualService(nil, nil, nil, nil, nil, 10)
			if _, err := svc.cachedEmbedding(context.Background(), "key", rec, tc.prompts, tc.image, tc.text); err != nil {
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

func TestVisualPromptsVersionAndWhitespaceInvariance(t *testing.T) {
	base := DefaultVisualPrompts
	withSpaces := VisualPrompts{
		Text:      "  " + base.Text + " ",
		Image:     "\t" + base.Image + "\n",
		ImageText: " " + base.ImageText + "  ",
	}
	if base.version() != withSpaces.version() {
		t.Fatalf("whitespace changed version: %s vs %s", base.version(), withSpaces.version())
	}
	if base.version() == (VisualPrompts{}).version() {
		t.Fatal("empty prompts must have a distinct cache version from defaults")
	}
	altText := base
	altText.Text = "Custom text prompt:"
	if altText.version() == base.version() {
		t.Fatal("changing text prompt must change cache version")
	}
	altImg := base
	altImg.Image = ""
	if altImg.version() == base.version() {
		t.Fatal("clearing image prompt must change cache version")
	}
	altIT := base
	altIT.ImageText = "Custom fused prompt:"
	if altIT.version() == base.version() {
		t.Fatal("changing image_text prompt must change cache version")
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

func TestDefaultVisualKMatchesDesign(t *testing.T) {
	if DefaultVisualK != 1000 {
		t.Fatalf("DefaultVisualK = %d, want 1000", DefaultVisualK)
	}
}

type blockingEmbedder struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	want    []float32
}

func (b *blockingEmbedder) Dimension() int { return len(b.want) }
func (b *blockingEmbedder) EmbedImages(context.Context, []string) ([][]float32, error) {
	return nil, nil
}
func (b *blockingEmbedder) EmbedImage(ctx context.Context, _, _ string) ([]float32, error) {
	return b.EmbedText(ctx, "")
}
func (b *blockingEmbedder) EmbedText(ctx context.Context, _ string) ([]float32, error) {
	if b.calls.Add(1) == 1 {
		close(b.started)
	}
	select {
	case <-b.release:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return b.want, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestCachedEmbeddingLeaderCancelDoesNotAbortWaiter(t *testing.T) {
	emb := &blockingEmbedder{
		started: make(chan struct{}),
		release: make(chan struct{}),
		want:    []float32{0.6, 0.8},
	}
	svc := NewVisualService(nil, nil, nil, nil, nil, 10)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := svc.cachedEmbedding(leaderCtx, "same-key", emb, DefaultVisualPrompts, "", "cat")
		leaderErrCh <- err
	}()
	<-emb.started

	waiterResCh := make(chan []float32, 1)
	waiterErrCh := make(chan error, 1)
	go func() {
		vec, err := svc.cachedEmbedding(context.Background(), "same-key", emb, DefaultVisualPrompts, "", "cat")
		waiterErrCh <- err
		waiterResCh <- vec
	}()

	// Give the waiter a moment to coalesce onto the in-flight key, then cancel the leader.
	time.Sleep(25 * time.Millisecond)
	cancelLeader()

	select {
	case err := <-leaderErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("leader did not return promptly after cancellation")
	}

	close(emb.release)

	select {
	case err := <-waiterErrCh:
		if err != nil {
			t.Fatalf("waiter unexpectedly failed after leader cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not receive result")
	}
	vec := <-waiterResCh
	if len(vec) != 2 || vec[0] != 0.6 || vec[1] != 0.8 {
		t.Fatalf("waiter vec = %v, want [0.6 0.8]", vec)
	}
	if got := emb.calls.Load(); got != 1 {
		t.Fatalf("embedder calls = %d, want 1", got)
	}
}
