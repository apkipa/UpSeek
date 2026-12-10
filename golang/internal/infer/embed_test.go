package infer

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	return NewHTTPEmbedder(srv.URL, "test-model", 3, "", driver)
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
	if body["encoding_format"] != "base64" {
		t.Fatalf("local_python encoding_format = %v, want base64", body["encoding_format"])
	}
}

func TestEmbedDecodesBase64LittleEndianFloat32(t *testing.T) {
	want := []float32{0.25, -0.5, 1.125, 0.0}
	buf := make([]byte, len(want)*4)
	for i, v := range want {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	b64 := base64.StdEncoding.EncodeToString(buf)

	var gotFmt any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotFmt = body["encoding_format"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":"`+b64+`"}]}`)
	}))
	defer srv.Close()

	e := NewHTTPEmbedder(srv.URL, "wemm", 4, "", "local_python")
	got, err := e.EmbedText(context.Background(), "query")
	if err != nil {
		t.Fatalf("EmbedText base64: %v", err)
	}
	if gotFmt != "base64" {
		t.Fatalf("encoding_format = %v, want base64", gotFmt)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded vec = %v, want %v", got, want)
	}
}

func TestEmbedOpenAICompatDowngradesBase64ToFloatAndRejectsBadVectors(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fmtVal, _ := body["encoding_format"].(string)
		seen = append(seen, fmtVal)
		if fmtVal == "base64" {
			http.Error(w, `{"error":"encoding_format base64 unsupported"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[0.25,-0.5]}]}`)
	}))
	defer srv.Close()

	e := NewHTTPEmbedder(srv.URL, "thirdparty", 2, "", "openai_compat")
	got, err := e.EmbedText(context.Background(), "hello")
	if err != nil {
		t.Fatalf("EmbedText downgrade: %v", err)
	}
	if !reflect.DeepEqual(seen, []string{"base64", "float"}) || !reflect.DeepEqual(got, []float32{0.25, -0.5}) {
		t.Fatalf("seen=%v got=%v", seen, got)
	}

	// Reject NaN in base64, null/empty in JSON, and dimension mismatch.
	nanBytes := make([]byte, 8)
	binary.LittleEndian.PutUint32(nanBytes[0:4], math.Float32bits(float32(math.NaN())))
	binary.LittleEndian.PutUint32(nanBytes[4:8], math.Float32bits(0.5))
	nanB64 := base64.StdEncoding.EncodeToString(nanBytes)
	for _, payload := range []string{
		`{"data":[{"index":0,"embedding":"` + nanB64 + `"}]}`,
		`{"data":[{"index":0,"embedding":null}]}`,
		`{"data":[{"index":0,"embedding":[]}]}`,
		`{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`,
	} {
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, payload)
		}))
		be := NewHTTPEmbedder(badSrv.URL, "m", 2, "", "local_python")
		if _, err := be.EmbedText(context.Background(), "q"); err == nil {
			badSrv.Close()
			t.Fatalf("expected rejection for payload %s", payload)
		}
		badSrv.Close()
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
