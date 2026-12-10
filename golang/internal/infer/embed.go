package infer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"upseek/internal/retry"
	"upseek/internal/throttle"
)

// DocumentInstruction is the candidate-frame semantic regularization prompt
// (DESIGN_v2 §4.1, DECISIONS.md). Derived from WeMM-Embedding mmeb_v3_eval's
// msvd_dataset.py TASK_INST_TGT ("Describe the visual content of this video.")
// for single <|image_pad|> frames (cos=0.9881 vs raw "video"); acts as an
// attention readout probe so VLM encoding focuses on scene/action semantics
// rather than raw lighting/color histograms. Pure image queries use the exact
// same instruction to stay in the 0-deg symmetric subspace.
const DocumentInstruction = "Describe the visual content of this video frame."

// embedLimiter is shared by every HTTPEmbedder instance so per-query clients do
// not reset the outbound budget (§1.3).
var embedLimiter = throttle.New(5, 2)

// Embedder is the visual/cross-modal encoding side of the inference service.
type Embedder interface {
	Dimension() int
	EmbedImages(ctx context.Context, urls []string) ([][]float32, error)
	EmbedText(ctx context.Context, text string) ([]float32, error)
	// EmbedImage encodes one image query; non-empty instruction appends a relational
	// text prompt (composed image+text queries), while empty instruction uses raw image encoding.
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
// provider-specific request fields (bailian needs enable_fusion and float JSON;
// local_python requests base64 little-endian float32; openai_compat prefers
// base64 and downgrades cleanly to float on HTTP 400/422, §4.1).
func NewHTTPEmbedder(base, model string, dim int, key, driver string) *HTTPEmbedder {
	return &HTTPEmbedder{base: OpenAIBaseURL(base), model: model, dim: dim, key: key, driver: driver, hc: &http.Client{Timeout: 10 * time.Minute}}
}

func (e *HTTPEmbedder) Dimension() int { return e.dim }

func (e *HTTPEmbedder) EmbedImages(ctx context.Context, urls []string) ([][]float32, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	input := make([]map[string]string, 0, len(urls))
	for _, u := range urls {
		input = append(input, map[string]string{"image": u, "text": DocumentInstruction})
	}
	return e.call(ctx, input, len(urls), e.fusion(false))
}

func (e *HTTPEmbedder) EmbedImage(ctx context.Context, image, instruction string) ([]float32, error) {
	item := map[string]string{"image": image}
	if instruction != "" {
		item["text"] = instruction
	}
	vecs, err := e.call(ctx, []map[string]string{item}, 1, e.fusion(true))
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

func (e *HTTPEmbedder) EmbedText(ctx context.Context, text string) ([]float32, error) {
	vecs, err := e.call(ctx, text, 1, e.fusion(true))
	if err != nil {
		return nil, err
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

func (e *HTTPEmbedder) encodingFormat() string {
	if e.driver == "bailian" {
		return "float"
	}
	return "base64"
}

func (e *HTTPEmbedder) call(ctx context.Context, input any, want int, fusion *bool) ([][]float32, error) {
	format := e.encodingFormat()
	vecs, status, err := e.doCall(ctx, input, want, fusion, format)
	if err != nil && e.driver == "openai_compat" && format == "base64" &&
		(status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
		vecs, _, err = e.doCall(ctx, input, want, fusion, "float")
	}
	return vecs, err
}

func (e *HTTPEmbedder) doCall(ctx context.Context, input any, want int, fusion *bool, format string) ([][]float32, int, error) {
	if err := embedLimiter.Wait(ctx); err != nil {
		return nil, 0, err
	}
	body := map[string]any{
		"model":           e.model,
		"input":           input,
		"dimensions":      e.dim,
		"encoding_format": format,
	}
	if fusion != nil {
		body["enable_fusion"] = *fusion
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.base+"/embeddings", bytes.NewReader(rawBody))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, resp.StatusCode, retry.After(fmt.Errorf("embeddings: 429 %s", string(raw[:min(len(raw), 300)])), retry.HeaderAfter(resp))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("embeddings: %d %s", resp.StatusCode, string(raw[:min(len(raw), 300)]))
	}
	var out struct {
		Data []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, resp.StatusCode, err
	}
	if len(out.Data) != want {
		return nil, resp.StatusCode, fmt.Errorf("embeddings: got %d items, want %d", len(out.Data), want)
	}
	vecs := make([][]float32, want)
	seen := make([]bool, want)
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, resp.StatusCode, fmt.Errorf("embeddings: index %d out of range [0, %d)", d.Index, len(vecs))
		}
		if seen[d.Index] {
			return nil, resp.StatusCode, fmt.Errorf("embeddings: duplicate index %d", d.Index)
		}
		vec, err := decodeEmbeddingField(d.Embedding)
		if err != nil {
			return nil, resp.StatusCode, fmt.Errorf("embeddings: item %d: %w", d.Index, err)
		}
		if e.dim > 0 && len(vec) != e.dim {
			return nil, resp.StatusCode, fmt.Errorf("embeddings: item %d dim %d != expected %d", d.Index, len(vec), e.dim)
		}
		seen[d.Index] = true
		vecs[d.Index] = vec
	}
	return vecs, resp.StatusCode, nil
}

func decodeEmbeddingField(raw json.RawMessage) ([]float32, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("empty embedding field")
	}
	if trimmed[0] == '"' {
		var b64 string
		if err := json.Unmarshal(trimmed, &b64); err != nil {
			return nil, err
		}
		buf, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("decode base64 embedding: %w", err)
		}
		if len(buf) == 0 || len(buf)%4 != 0 {
			return nil, fmt.Errorf("invalid base64 embedding byte length %d", len(buf))
		}
		vec := make([]float32, len(buf)/4)
		for i := range vec {
			v := math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return nil, fmt.Errorf("non-finite float32 at index %d", i)
			}
			vec[i] = v
		}
		return vec, nil
	}
	var vec []float32
	if err := json.Unmarshal(trimmed, &vec); err != nil {
		return nil, err
	}
	if len(vec) == 0 {
		return nil, fmt.Errorf("empty embedding vector")
	}
	for i, v := range vec {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("non-finite float32 at index %d", i)
		}
	}
	return vec, nil
}
