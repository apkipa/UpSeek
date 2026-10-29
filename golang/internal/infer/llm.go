package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"upseek/internal/retry"
	"upseek/internal/throttle"
)

// LLMClient asks a chat model for one structured JSON document.
type LLMClient interface {
	CompleteJSON(ctx context.Context, system, user string, schema map[string]any) ([]byte, error)
	Name() string
}

// llmLimiter guards the shared chat-completion budget (§1.3).
var llmLimiter = throttle.New(2, 1)

type VisionLLM interface {
	CompleteJSONWithImage(ctx context.Context, system, user, imageURL string, schema map[string]any) ([]byte, error)
}

// HTTPLLM speaks the OpenAI-compatible /chat/completions contract directly.
// The official SDK links every generated API surface (including realtime and
// websocket types); this deployment only needs one non-streaming call, so the
// narrower client keeps the dependency graph and binary smaller.
type HTTPLLM struct {
	base  string
	key   string
	model string
	hc    *http.Client
}

func NewHTTPLLM(base, key, model string) *HTTPLLM {
	return &HTTPLLM{
		base:  strings.TrimRight(base, "/"),
		key:   key,
		model: model,
		hc:    &http.Client{},
	}
}

func (c *HTTPLLM) Name() string { return c.model }

func (c *HTTPLLM) CompleteJSON(ctx context.Context, system, user string, schema map[string]any) ([]byte, error) {
	return c.complete(ctx, system, user, "", schema)
}

func (c *HTTPLLM) CompleteJSONWithImage(ctx context.Context, system, user, imageURL string, schema map[string]any) ([]byte, error) {
	return c.complete(ctx, system, user, imageURL, schema)
}

// complete asks for one strict JSON object. The request body mirrors the
// response_format contract in §5.4; retries stay with the pipeline, not the
// HTTP client.
func (c *HTTPLLM) complete(ctx context.Context, system, user, imageURL string, schema map[string]any) ([]byte, error) {
	if err := llmLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	var userContent any = user
	if imageURL != "" {
		userContent = []any{
			map[string]any{"type": "text", "text": user},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": imageURL}},
		}
	}
	body := map[string]any{
		"model": c.model,
		"messages": []any{
			map[string]any{"role": "system", "content": system},
			map[string]any{"role": "user", "content": userContent},
		},
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "summary",
				"schema": schema,
			},
		},
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("llm: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, retry.After(fmt.Errorf("llm: 429 %s", strings.TrimSpace(string(raw[:min(len(raw), 300)]))), retryAfter(resp))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("llm: %d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), strings.TrimSpace(string(raw[:min(len(raw), 300)])))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("llm: decode: %w", err)
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("llm: empty choices")
	}
	return []byte(out.Choices[0].Message.Content), nil
}

// StubLLM returns a deterministic document so the pipeline can run without a
// GPU or API key.
type StubLLM struct{ durationSec int }

func NewStubLLM(durationSec int) *StubLLM { return &StubLLM{durationSec: durationSec} }

func (s *StubLLM) Name() string { return "stub-llm" }

func (s *StubLLM) CompleteJSON(context.Context, string, string, map[string]any) ([]byte, error) {
	end := s.durationSec
	if end <= 0 {
		end = 60
	}
	doc := map[string]any{
		"overall_summary": "stub summary",
		"chapters": []map[string]any{
			{"start_sec": 0, "end_sec": end / 2, "title": "opening", "summary": "stub chapter one"},
			{"start_sec": end / 2, "end_sec": end, "title": "closing", "summary": "stub chapter two"},
		},
	}
	return json.Marshal(doc)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
