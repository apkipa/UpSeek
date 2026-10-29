package infer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPLLMImageMessage(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`))
	}))
	defer srv.Close()

	c := NewHTTPLLM(srv.URL, "", "vision-model")
	if _, err := c.CompleteJSONWithImage(context.Background(), "sys", "prompt", "https://example.invalid/cover.webp", map[string]any{"type": "object"}); err != nil {
		t.Fatalf("CompleteJSONWithImage: %v", err)
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %d", len(msgs))
	}
	user, _ := msgs[1].(map[string]any)
	parts, ok := user["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("image content parts = %#v", user["content"])
	}
	img, _ := parts[1].(map[string]any)
	imgURL, _ := img["image_url"].(map[string]any)
	if imgURL["url"] != "https://example.invalid/cover.webp" {
		t.Fatalf("image url = %#v", imgURL["url"])
	}

	if _, err := c.CompleteJSON(context.Background(), "sys", "prompt", map[string]any{"type": "object"}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	msgs, _ = body["messages"].([]any)
	user, _ = msgs[1].(map[string]any)
	if _, ok := user["content"].(string); !ok {
		t.Fatalf("text-only content = %#v", user["content"])
	}
}
