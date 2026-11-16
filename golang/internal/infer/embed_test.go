package infer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// captureEmbedder records the request body the service would receive.
func captureEmbedderDriver(t *testing.T, out *map[string]any, driver string) *HTTPEmbedder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, out); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,2,3]}]}`)
	}))
	t.Cleanup(srv.Close)
	return NewHTTPEmbedder(srv.URL, "test-model", 2048, "", driver)
}

func firstInput(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	list, ok := body["input"].([]any)
	if !ok || len(list) == 0 {
		t.Fatalf("input missing: %#v", body["input"])
	}
	item, ok := list[0].(map[string]any)
	if !ok {
		t.Fatalf("input[0] is not an object")
	}
	return item
}

func TestEmbedImagesCarriesDocumentInstruction(t *testing.T) {
	var body map[string]any
	e := captureEmbedder(t, &body)
	if _, err := e.EmbedImages(context.Background(), []string{"items/7/0001.webp"}); err != nil {
		t.Fatalf("EmbedImages: %v", err)
	}
	item := firstInput(t, body)
	if item["text"] != DocumentInstruction {
		t.Fatalf("text = %v, want %q", item["text"], DocumentInstruction)
	}
	if item["image"] != "items/7/0001.webp" {
		t.Fatalf("image = %v", item["image"])
	}
}

func TestEmbedImageOmitsEmptyInstruction(t *testing.T) {
	var body map[string]any
	e := captureEmbedder(t, &body)
	if _, err := e.EmbedImage(context.Background(), "data:image/jpeg;base64,AA", ""); err != nil {
		t.Fatalf("EmbedImage: %v", err)
	}
	item := firstInput(t, body)
	if _, hasText := item["text"]; hasText {
		t.Fatalf("unexpected text field %v, want pure image query", item["text"])
	}
	if item["image"] != "data:image/jpeg;base64,AA" {
		t.Fatalf("image = %v", item["image"])
	}
}

func TestEmbedImageCarriesFusedInstruction(t *testing.T) {
	var body map[string]any
	e := captureEmbedder(t, &body)
	if _, err := e.EmbedImage(context.Background(), "data:image/jpeg;base64,AA", "Find the video frame."); err != nil {
		t.Fatalf("EmbedImage: %v", err)
	}
	item := firstInput(t, body)
	if item["text"] != "Find the video frame." {
		t.Fatalf("text = %v", item["text"])
	}
	if item["image"] != "data:image/jpeg;base64,AA" {
		t.Fatalf("image = %v", item["image"])
	}
}

func TestBailianFusionFlag(t *testing.T) {
	var body map[string]any
	e := captureEmbedderDriver(t, &body, "bailian")
	if _, err := e.EmbedImages(context.Background(), []string{"u"}); err != nil {
		t.Fatalf("EmbedImages: %v", err)
	}
	if v, ok := body["enable_fusion"].(bool); !ok || v {
		t.Fatalf("batch fusion = %v, want false", body["enable_fusion"])
	}
	if _, err := e.EmbedImage(context.Background(), "img", "q"); err != nil {
		t.Fatalf("EmbedImage: %v", err)
	}
	if v, ok := body["enable_fusion"].(bool); !ok || !v {
		t.Fatalf("query fusion = %v, want true", body["enable_fusion"])
	}
	if _, err := e.EmbedText(context.Background(), "q"); err != nil {
		t.Fatalf("EmbedText: %v", err)
	}
	if v, ok := body["enable_fusion"].(bool); !ok || !v {
		t.Fatalf("text-query fusion = %v, want true", body["enable_fusion"])
	}
}

func TestLocalDriverOmitsFusion(t *testing.T) {
	var body map[string]any
	e := captureEmbedderDriver(t, &body, "local_python")
	if _, err := e.EmbedImages(context.Background(), []string{"u"}); err != nil {
		t.Fatalf("EmbedImages: %v", err)
	}
	if _, ok := body["enable_fusion"]; ok {
		t.Fatalf("local_python must not send enable_fusion")
	}
}

// captureEmbedder keeps the older two-argument call sites on the local driver.
func captureEmbedder(t *testing.T, out *map[string]any) *HTTPEmbedder {
	return captureEmbedderDriver(t, out, "local_python")
}

func TestEmbedRejectsInvalidCountOrIndex(t *testing.T) {
	for _, tc := range []struct {
		urls    []string
		payload string
	}{
		{[]string{"u"}, `{"data":[]}`},
		{[]string{"u1", "u2"}, `{"data":[{"index":0,"embedding":[1,2]}]}`},
		{[]string{"u"}, `{"data":[{"index":-1,"embedding":[1,2]}]}`},
		{[]string{"u"}, `{"data":[{"index":1,"embedding":[1,2]}]}`},
		{[]string{"u1", "u2"}, `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[2]}]}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, tc.payload)
		}))
		e := NewHTTPEmbedder(srv.URL+"/v1/", "m", 2, "", "openai_compat")
		if _, err := e.EmbedImages(context.Background(), tc.urls); err == nil {
			srv.Close()
			t.Fatalf("expected error for urls=%v payload=%s", tc.urls, tc.payload)
		}
		srv.Close()
	}
}

func TestOpenAIBaseURLPreservesCustomPathsAndDefaultsBareOrigin(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/chat/completions" || r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/compatible-mode/v1/chat/completions" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{}"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,2]}]}`)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		base     string
		wantEmb  string
		wantChat string
	}{
		{srv.URL, "/v1/embeddings", "/v1/chat/completions"},
		{srv.URL + "/", "/v1/embeddings", "/v1/chat/completions"},
		{srv.URL + "/v1", "/v1/embeddings", "/v1/chat/completions"},
		{srv.URL + "/v1/", "/v1/embeddings", "/v1/chat/completions"},
		{srv.URL + "/compatible-mode/v1/", "/compatible-mode/v1/embeddings", "/compatible-mode/v1/chat/completions"},
		{srv.URL + "/api/v3/", "/api/v3/embeddings", "/api/v3/chat/completions"},
	} {
		path = ""
		e := NewHTTPEmbedder(tc.base, "m", 2, "", "openai_compat")
		if _, err := e.EmbedText(context.Background(), "q"); err != nil {
			t.Fatalf("embed base %q: %v", tc.base, err)
		}
		if path != tc.wantEmb {
			t.Fatalf("embed base %q requested %q, want %q", tc.base, path, tc.wantEmb)
		}

		path = ""
		llm := NewHTTPLLM(tc.base, "", "m")
		if _, err := llm.CompleteJSON(context.Background(), "s", "u", map[string]any{"type": "object"}); err != nil {
			t.Fatalf("llm base %q: %v", tc.base, err)
		}
		if path != tc.wantChat {
			t.Fatalf("llm base %q requested %q, want %q", tc.base, path, tc.wantChat)
		}
	}
}
