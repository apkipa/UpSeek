package infer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"upseek/internal/retry"
)

// The LLM client is an external contract: assert the SDK emits the schema
// response format and the multimodal part shape the design relies on.
func TestHTTPLLMStructuredAndVision(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls++
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("authorization = %q", got)
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			ResponseFormat struct {
				Type       string `json:"type"`
				JSONSchema struct {
					Name   string         `json:"name"`
					Schema map[string]any `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		if body.Model != "test-model" || body.ResponseFormat.Type != "json_schema" || body.ResponseFormat.JSONSchema.Name != "summary" {
			t.Errorf("body = %+v", body)
		}
		if body.ResponseFormat.JSONSchema.Schema["type"] != "object" {
			t.Errorf("schema type missing: %+v", body.ResponseFormat.JSONSchema.Schema)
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
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"}}]}`))
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL+"/v1", "sk-test", "test-model")
	schema := map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}}
	out, err := c.CompleteJSON(context.Background(), "sys", "hello", schema)
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if string(out) != "{\"ok\":true}" {
		t.Fatalf("out = %s", out)
	}
	out, err = c.CompleteJSONWithImage(context.Background(), "sys", "hello", "https://example.test/frame.webp", schema)
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	if string(out) != "{\"ok\":true}" {
		t.Fatalf("image out = %s", out)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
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
