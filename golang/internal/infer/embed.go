package infer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"time"

	"upseek/internal/retry"
	"upseek/internal/throttle"
)

// DocumentInstruction is the candidate-frame prompt from §5.2; the query side
// uses its own prompts, and both sides must be built from this one table.
const DocumentInstruction = "Describe the visual content of this video frame."

// embedLimiter is shared by every HTTPEmbedder instance so per-query clients do
// not reset the outbound budget (§1.3).
var embedLimiter = throttle.New(5, 2)

// Embedder is the visual/cross-modal encoding side of the inference service.
type Embedder interface {
	Dimension() int
	EmbedImages(ctx context.Context, urls []string) ([][]float32, error)
	EmbedText(ctx context.Context, text string) ([]float32, error)
	// EmbedImage encodes one image together with the task instruction, which is
	// how DESIGN_v2 §5.2 renders every image query.
	EmbedImage(ctx context.Context, image, instruction string) ([]float32, error)
}

type HTTPEmbedder struct {
	base   string
	model  string
	dim    int
	key    string
	driver string
	hc     *http.Client
}

// NewHTTPEmbedder builds an OpenAI-compatible encoder. driver selects the
// provider-specific request fields (bailian needs enable_fusion, §4.1).
func NewHTTPEmbedder(base, model string, dim int, key, driver string) *HTTPEmbedder {
	return &HTTPEmbedder{base: base, model: model, dim: dim, key: key, driver: driver, hc: &http.Client{Timeout: 10 * time.Minute}}
}

func (e *HTTPEmbedder) Dimension() int { return e.dim }

func (e *HTTPEmbedder) EmbedImages(ctx context.Context, urls []string) ([][]float32, error) {
	input := make([]map[string]string, 0, len(urls))
	for _, u := range urls {
		input = append(input, map[string]string{"image": u, "text": DocumentInstruction})
	}
	return e.call(ctx, input, e.fusion(false))
}

func (e *HTTPEmbedder) EmbedImage(ctx context.Context, image, instruction string) ([]float32, error) {
	vecs, err := e.call(ctx, []map[string]string{{"image": image, "text": instruction}}, e.fusion(true))
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 {
		return nil, fmt.Errorf("expected one embedding, got %d", len(vecs))
	}
	return vecs[0], nil
}

func (e *HTTPEmbedder) EmbedText(ctx context.Context, text string) ([]float32, error) {
	vecs, err := e.call(ctx, text, e.fusion(true))
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 {
		return nil, fmt.Errorf("expected one embedding, got %d", len(vecs))
	}
	return vecs[0], nil
}

// fusion returns the provider-specific flag: bailian enables fusion only for
// query-side encoding and disables it for batch frame ingestion (§4.1).
func (e *HTTPEmbedder) fusion(query bool) *bool {
	if e.driver != "bailian" {
		return nil
	}
	v := query
	return &v
}

func (e *HTTPEmbedder) call(ctx context.Context, input any, fusion *bool) ([][]float32, error) {
	if err := embedLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	body := map[string]any{
		"model":           e.model,
		"input":           input,
		"dimensions":      e.dim,
		"encoding_format": "float",
	}
	if fusion != nil {
		body["enable_fusion"] = *fusion
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.base+"/v1/embeddings", bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, retry.After(fmt.Errorf("embeddings: 429 %s", string(raw[:min(len(raw), 300)])), retryAfter(resp))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings: %d %s", resp.StatusCode, string(raw[:min(len(raw), 300)]))
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	vecs := make([][]float32, len(out.Data))
	for _, d := range out.Data {
		vecs[d.Index] = d.Embedding
	}
	return vecs, nil
}

// StubEmbedder produces deterministic vectors so the pipeline can be exercised
// without a GPU. Identical inputs map to identical vectors; different inputs are
// unrelated, which is enough to validate the write/search state machine.
type StubEmbedder struct{ dim int }

func NewStubEmbedder(dim int) *StubEmbedder { return &StubEmbedder{dim: dim} }

func (s *StubEmbedder) Dimension() int { return s.dim }

func (s *StubEmbedder) EmbedImages(_ context.Context, urls []string) ([][]float32, error) {
	out := make([][]float32, len(urls))
	for i, u := range urls {
		out[i] = s.vector(DocumentInstruction + " |image| " + u)
	}
	return out, nil
}

func (s *StubEmbedder) EmbedText(_ context.Context, text string) ([]float32, error) {
	return s.vector(text), nil
}

func (s *StubEmbedder) EmbedImage(_ context.Context, image, instruction string) ([]float32, error) {
	return s.vector(instruction + " |image| " + image), nil
}

func (s *StubEmbedder) vector(seed string) []float32 {
	sum := sha256.Sum256([]byte(seed))
	r := rand.New(rand.NewSource(int64(binary.LittleEndian.Uint64(sum[:8]))))
	v := make([]float32, s.dim)
	var norm float64
	for i := range v {
		x := r.Float64()*2 - 1
		v[i] = float32(x)
		norm += x * x
	}
	norm = math.Sqrt(norm)
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
	return v
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// retryAfter honours the server's Retry-After seconds, defaulting to 30s.
func retryAfter(resp *http.Response) time.Duration {
	if v := resp.Header.Get("Retry-After"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}
