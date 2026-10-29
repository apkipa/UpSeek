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
