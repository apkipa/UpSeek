package infer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"upseek/internal/retry"
	"upseek/internal/throttle"
)

const (
	defaultHeaderTimeout     = 90 * time.Second
	defaultStreamIdleTimeout = 90 * time.Second
	maxLLMResponseBytes      = 8 << 20
)

var (
	// ErrStreamIdle indicates no SSE bytes arrived within the per-chunk idle window.
	ErrStreamIdle = errors.New("stream idle timeout")
	// ErrTruncated indicates generation hit max_tokens before finishing the JSON object.
	ErrTruncated = errors.New("output truncated at max_tokens")
)

// JSONExtractError reports that the model completed normally (HTTP 200) but its
// response text did not contain an extractable JSON object.
type JSONExtractError struct {
	Raw string
	Err error
}

func (e *JSONExtractError) Error() string { return e.Err.Error() }
func (e *JSONExtractError) Unwrap() error { return e.Err }

// StreamProgress reports cumulative characters received during an SSE chat stream.
type StreamProgress struct {
	ReasoningChars int
	ContentChars   int
}

type streamProgressKey struct{}

// WithStreamProgress attaches an optional observer invoked as SSE chunks arrive.
func WithStreamProgress(ctx context.Context, fn func(StreamProgress)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, streamProgressKey{}, fn)
}

func streamProgressFromContext(ctx context.Context) func(StreamProgress) {
	fn, _ := ctx.Value(streamProgressKey{}).(func(StreamProgress))
	return fn
}

// LLMClient asks a chat model for one structured JSON document.
type LLMClient interface {
	CompleteJSON(ctx context.Context, system, user string, schema map[string]any) ([]byte, error)
	Name() string
}

// llmLimiter guards the shared chat-completion budget (§1.3).
var llmLimiter = throttle.New(2, 1)

type VisionLLM interface {
	CompleteJSONWithImage(ctx context.Context, system, user, imageURL string, schema map[string]any) ([]byte, error)
	CompleteJSONWithImages(ctx context.Context, system, user string, imageURLs []string, schema map[string]any) ([]byte, error)
}

// HTTPLLM speaks the OpenAI-compatible /chat/completions contract over SSE
// (stream: true) so reasoning tokens and incremental deltas keep reverse proxies
// and NAT gateways alive throughout long completions.
type HTTPLLM struct {
	base        string
	key         string
	model       string
	hc          *http.Client
	idleTimeout time.Duration
}

func NewHTTPLLM(base, key, model string) *HTTPLLM {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = defaultHeaderTimeout
	return &HTTPLLM{
		base:  OpenAIBaseURL(base),
		key:   key,
		model: model,
		// No fixed wall-clock Client.Timeout: active SSE streams are guarded by
		// per-chunk idleTimeout so long reasoning + long-video summaries never abort mid-flight.
		hc:          &http.Client{Transport: tr},
		idleTimeout: defaultStreamIdleTimeout,
	}
}

func (c *HTTPLLM) Name() string { return c.model }

func (c *HTTPLLM) CompleteJSON(ctx context.Context, system, user string, schema map[string]any) ([]byte, error) {
	return c.complete(ctx, system, user, nil, schema)
}

func (c *HTTPLLM) CompleteJSONWithImage(ctx context.Context, system, user, imageURL string, schema map[string]any) ([]byte, error) {
	var imgs []string
	if imageURL != "" {
		imgs = []string{imageURL}
	}
	return c.complete(ctx, system, user, imgs, schema)
}

func (c *HTTPLLM) CompleteJSONWithImages(ctx context.Context, system, user string, imageURLs []string, schema map[string]any) ([]byte, error) {
	return c.complete(ctx, system, user, imageURLs, schema)
}

func (c *HTTPLLM) complete(ctx context.Context, system, user string, imageURLs []string, _ map[string]any) ([]byte, error) {
	if err := llmLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	out, retryNoFormat, err := c.doStreamAttempt(ctx, system, user, imageURLs, true)
	if err != nil && retryNoFormat {
		out, _, err = c.doStreamAttempt(ctx, system, user, imageURLs, false)
	}
	return out, err
}

func (c *HTTPLLM) doStreamAttempt(
	ctx context.Context,
	system, user string,
	imageURLs []string,
	useJSONObject bool,
) ([]byte, bool, error) {
	var userContent any = user
	if len(imageURLs) > 0 {
		parts := make([]any, 0, 1+len(imageURLs))
		parts = append(parts, map[string]any{"type": "text", "text": user})
		for _, u := range imageURLs {
			if u != "" {
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}})
			}
		}
		if len(parts) > 1 {
			userContent = parts
		}
	}
	body := map[string]any{
		"model":  c.model,
		"stream": true,
		"messages": []any{
			map[string]any{"role": "system", "content": system},
			map[string]any{"role": "user", "content": userContent},
		},
	}
	if useJSONObject {
		body["response_format"] = map[string]any{"type": "json_object"}
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, false, fmt.Errorf("llm: encode: %w", err)
	}

	idle := c.idleTimeout
	if idle <= 0 {
		idle = defaultStreamIdleTimeout
	}
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idleTimer := time.AfterFunc(idle, func() {
		cancel(ErrStreamIdle)
	})
	defer idleTimer.Stop()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.base+"/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return nil, false, fmt.Errorf("llm: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() == nil && errors.Is(context.Cause(reqCtx), ErrStreamIdle) {
			return nil, false, retry.After(fmt.Errorf("llm: %w", ErrStreamIdle), 0)
		}
		return nil, false, fmt.Errorf("llm: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	idleTimer.Reset(idle)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		snippet := strings.TrimSpace(string(rawErr[:min(len(rawErr), 300)]))
		switch resp.StatusCode {
		case http.StatusTooManyRequests,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return nil, false, retry.After(
				fmt.Errorf("llm: %d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), snippet),
				retry.HeaderAfter(resp),
			)
		}
		if useJSONObject && resp.StatusCode == http.StatusBadRequest && mentionsResponseFormat(snippet) {
			return nil, true, fmt.Errorf("llm: 400 %s", snippet)
		}
		return nil, false, fmt.Errorf("llm: %d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), snippet)
	}

	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	var content string
	if strings.Contains(ctype, "text/event-stream") {
		content, err = readSSEContent(resp.Body, func() {
			idleTimer.Reset(idle)
		}, streamProgressFromContext(ctx))
	} else {
		content, err = readSingleJSONContent(resp.Body)
	}
	if err != nil {
		if ctx.Err() == nil && errors.Is(context.Cause(reqCtx), ErrStreamIdle) {
			return nil, false, retry.After(fmt.Errorf("llm: %w", ErrStreamIdle), 0)
		}
		return nil, false, err
	}

	cleaned, err := ExtractJSONObject(content)
	if err != nil {
		if strings.TrimSpace(content) != "" {
			return nil, false, &JSONExtractError{Raw: content, Err: err}
		}
		return nil, false, err
	}
	return cleaned, false, nil
}

func mentionsResponseFormat(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "response_format") || strings.Contains(lower, "json_object")
}

func readSSEContent(r io.Reader, onChunk func(), onProgress func(StreamProgress)) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)

	var (
		buf            strings.Builder
		reasoningChars int
		contentChars   int
		sawAnyChunk    bool
	)
	for scanner.Scan() {
		if onChunk != nil {
			onChunk()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var frame struct {
			Error *struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
				Message *struct {
					Content string `json:"content"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			return "", fmt.Errorf("llm: decode stream chunk: %w", err)
		}
		if frame.Error != nil {
			msg := strings.TrimSpace(frame.Error.Message)
			if msg == "" {
				msg = frame.Error.Type
			}
			return "", fmt.Errorf("llm: stream error: %s", msg)
		}
		sawAnyChunk = true
		for _, ch := range frame.Choices {
			updated := false
			if ch.Delta.ReasoningContent != "" {
				reasoningChars += utf8.RuneCountInString(ch.Delta.ReasoningContent)
				updated = true
			}
			piece := ch.Delta.Content
			if piece == "" && ch.Message != nil {
				piece = ch.Message.Content
			}
			if piece != "" {
				if buf.Len()+len(piece) > maxLLMResponseBytes {
					return "", errors.New("llm: stream response exceeds 8 MiB limit")
				}
				buf.WriteString(piece)
				contentChars += utf8.RuneCountInString(piece)
				updated = true
			}
			if updated && onProgress != nil {
				onProgress(StreamProgress{
					ReasoningChars: reasoningChars,
					ContentChars:   contentChars,
				})
			}
			if ch.FinishReason == "length" {
				return "", fmt.Errorf("llm: %w", ErrTruncated)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("llm: stream read: %w", err)
	}
	if !sawAnyChunk && buf.Len() == 0 {
		return "", errors.New("llm: empty stream")
	}
	return buf.String(), nil
}

func readSingleJSONContent(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxLLMResponseBytes))
	if err != nil {
		return "", fmt.Errorf("llm: read: %w", err)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("llm: decode: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("llm: empty choices")
	}
	if out.Choices[0].FinishReason == "length" {
		return "", fmt.Errorf("llm: %w", ErrTruncated)
	}
	return out.Choices[0].Message.Content, nil
}

// ExtractJSONObject strips optional Markdown code fences or surrounding prose
// and returns the outermost JSON object slice.
func ExtractJSONObject(s string) ([]byte, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil, errors.New("llm: empty content")
	}
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			trimmed = trimmed[nl+1:]
		} else {
			trimmed = strings.TrimPrefix(trimmed, "```")
		}
		if end := strings.LastIndex(trimmed, "```"); end >= 0 {
			trimmed = trimmed[:end]
		}
		trimmed = strings.TrimSpace(trimmed)
	}
	if len(trimmed) > 0 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' {
		return []byte(trimmed), nil
	}
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return []byte(trimmed[start : end+1]), nil
	}
	return nil, errors.New("llm: response does not contain a JSON object")
}
