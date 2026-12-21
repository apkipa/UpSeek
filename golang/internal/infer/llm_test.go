package infer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"upseek/internal/retry"
)

func TestHTTPLLMSSEStreamingReasoningAndVision(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "text/event-stream" {
			t.Errorf("accept = %q", got)
		}
		var body struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			ResponseFormat struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		if body.Model != "test-model" || !body.Stream || body.ResponseFormat.Type != "json_object" {
			t.Errorf("body = %+v", body)
		}
		if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[1].Role != "user" {
			t.Fatalf("messages = %+v", body.Messages)
		}
		var content string
		if err := json.Unmarshal(body.Messages[1].Content, &content); err == nil {
			if content != "hello" {
				t.Errorf("text = %q", content)
			}
		} else {
			var parts []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			}
			if err := json.Unmarshal(body.Messages[1].Content, &parts); err != nil {
				t.Fatalf("content: %v", err)
			}
			if len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "image_url" || !strings.Contains(parts[1].ImageURL.URL, "example.test/frame.webp") {
				t.Errorf("parts = %+v", parts)
			}
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher, _ := w.(http.Flusher)
		frames := []string{
			": keep-alive\n\n",
			`data: {"choices":[{"delta":{"role":"assistant","reasoning_content":"先分析字幕时间轴"}}]}` + "\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\"```json\\n{\\\"ok\\\":\"}}]}\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\"true}\\n```\"}}]}\n\n",
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n",
			"data: [DONE]\n\n",
		}
		for _, f := range frames {
			_, _ = fmt.Fprint(w, f)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL+"/v1", "sk-test", "test-model")
	var lastProgress StreamProgress
	ctx := WithStreamProgress(context.Background(), func(p StreamProgress) {
		lastProgress = p
	})
	schema := map[string]any{"type": "object"}
	out, err := c.CompleteJSON(ctx, "sys", "hello", schema)
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if string(out) != `{"ok":true}` {
		t.Fatalf("out = %s", out)
	}
	if lastProgress.ReasoningChars != 8 || lastProgress.ContentChars == 0 {
		t.Fatalf("unexpected stream progress = %+v", lastProgress)
	}

	out, err = c.CompleteJSONWithImage(context.Background(), "sys", "hello", "https://example.test/frame.webp", schema)
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	if string(out) != `{"ok":true}` {
		t.Fatalf("image out = %s", out)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestHTTPLLMRollsBackResponseFormatOn400(t *testing.T) {
	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, hasRF := body["response_format"]; hasRF {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"response_format json_object is not supported for this model"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"fallback\\\":1}\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL, "", "strict-model")
	out, err := c.CompleteJSON(context.Background(), "sys", "hello", nil)
	if err != nil {
		t.Fatalf("CompleteJSON fallback failed: %v", err)
	}
	if attempts != 2 || string(out) != `{"fallback":1}` {
		t.Fatalf("attempts=%d out=%s", attempts, out)
	}
}

func TestHTTPLLMPerChunkIdleTimeoutResetsWhileStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		// Send 4 chunks spaced 45ms apart (total 180ms > 100ms idleTimeout) to prove
		// active streaming resets the idle timer instead of hitting a fixed wall-clock cap.
		for _, part := range []string{`{"a":`, `1,`, `"b":`, `2}`} {
			time.Sleep(45 * time.Millisecond)
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", part)
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL, "", "slow-thinker")
	c.idleTimeout = 100 * time.Millisecond
	out, err := c.CompleteJSON(context.Background(), "sys", "hello", nil)
	if err != nil {
		t.Fatalf("active stream unexpectedly timed out: %v", err)
	}
	if string(out) != `{"a":1,"b":2}` {
		t.Fatalf("out = %s", out)
	}

	// Now stall longer than idleTimeout to verify dead connections fail promptly.
	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		time.Sleep(250 * time.Millisecond)
	}))
	defer stallSrv.Close()

	cStall := NewHTTPLLM(stallSrv.URL, "", "stalled-model")
	cStall.idleTimeout = 80 * time.Millisecond
	_, err = cStall.CompleteJSON(context.Background(), "sys", "hello", nil)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("expected ErrStreamIdle, got %v", err)
	}
	if d, ok := retry.Delay(err); !ok || d != 30*time.Second {
		t.Fatalf("expected retryable 30s delay for ErrStreamIdle, got delay=%v ok=%v", d, ok)
	}
}

func TestHTTPLLMRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("slow down"))
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL, "", "test-model")
	_, err := c.CompleteJSON(context.Background(), "sys", "hello", map[string]any{"type": "object"})
	if err == nil {
		t.Fatal("expected 429 error")
	}
	d, ok := retry.Delay(err)
	if !ok || d != 7*time.Second {
		t.Fatalf("delay = %v (retryable=%v), err = %v", d, ok, err)
	}
}

func TestHTTPLLMTransient5xxAreRetryableAndNonJSONWrapsExtractError(t *testing.T) {
	for _, code := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("upstream temporarily unavailable"))
		}))
		c := NewHTTPLLM(srv.URL, "", "test-model")
		_, err := c.CompleteJSON(context.Background(), "sys", "hello", nil)
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: expected error", code)
		}
		if d, ok := retry.Delay(err); !ok || d != 30*time.Second {
			t.Fatalf("status %d: delay=%v retryable=%v err=%v", code, d, ok, err)
		}
	}

	// Non-JSON 200 completion wraps JSONExtractError so callers can run bounded repair.
	proseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"这是一段没有JSON对象的自然语言回答\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer proseSrv.Close()

	c := NewHTTPLLM(proseSrv.URL, "", "test-model")
	_, err := c.CompleteJSON(context.Background(), "sys", "hello", nil)
	var extractErr *JSONExtractError
	if !errors.As(err, &extractErr) {
		t.Fatalf("expected *JSONExtractError, got %T: %v", err, err)
	}
	if !strings.Contains(extractErr.Raw, "自然语言回答") {
		t.Fatalf("extractErr.Raw = %q", extractErr.Raw)
	}
	if _, ok := retry.Delay(err); ok {
		t.Fatalf("JSONExtractError should not be retry.Delay-retryable")
	}
}
