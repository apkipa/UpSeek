package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateStubConfig(t *testing.T) {
	raw := []byte(`{"active_model":"s","models":{"s":{"driver":"stub","dim":8}}}`)
	if err := Validate(context.Background(), KeyVisual, raw); err != nil {
		t.Fatalf("stub config: %v", err)
	}
}

func TestValidateProbesVisualReadyz(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ready":true,"model":"m","mrl_dims":[64,2048]}`))
	}))
	defer srv.Close()

	good := []byte(fmt.Sprintf(`{"active_model":"v","models":{"v":{"driver":"local_python","endpoint":%q,"model":"m","dim":2048}}}`, srv.URL))
	if err := Validate(context.Background(), KeyVisual, good); err != nil {
		t.Fatalf("matching readyz rejected: %v", err)
	}

	badDim := []byte(fmt.Sprintf(`{"active_model":"v","models":{"v":{"driver":"local_python","endpoint":%q,"model":"m","dim":512}}}`, srv.URL))
	if err := Validate(context.Background(), KeyVisual, badDim); err == nil || !strings.Contains(err.Error(), "dim") {
		t.Fatalf("dim mismatch not rejected: %v", err)
	}

	badModel := []byte(fmt.Sprintf(`{"active_model":"v","models":{"v":{"driver":"local_python","endpoint":%q,"model":"other","dim":2048}}}`, srv.URL))
	if err := Validate(context.Background(), KeyVisual, badModel); err == nil || !strings.Contains(err.Error(), "serves") {
		t.Fatalf("model mismatch not rejected: %v", err)
	}
}

func TestValidateProbesASRReadyzModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ready":true,"model":"moss"}`))
	}))
	defer srv.Close()

	good := []byte(fmt.Sprintf(`{"active_model":"a","models":{"a":{"driver":"local_python","endpoint":%q,"model":"moss"}}}`, srv.URL))
	if err := Validate(context.Background(), KeyASR, good); err != nil {
		t.Fatalf("matching ASR readyz rejected: %v", err)
	}

	bad := []byte(fmt.Sprintf(`{"active_model":"a","models":{"a":{"driver":"local_python","endpoint":%q,"model":"other"}}}`, srv.URL))
	if err := Validate(context.Background(), KeyASR, bad); err == nil || !strings.Contains(err.Error(), "serves") {
		t.Fatalf("ASR model mismatch not rejected: %v", err)
	}
}

func TestValidateRejectsASRReadyzWithoutModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ready":true}`))
	}))
	defer srv.Close()

	raw := []byte(fmt.Sprintf(`{"active_model":"a","models":{"a":{"driver":"local_python","endpoint":%q,"model":"moss"}}}`, srv.URL))
	if err := Validate(context.Background(), KeyASR, raw); err == nil || !strings.Contains(err.Error(), "did not report") {
		t.Fatalf("ASR readyz without model not rejected: %v", err)
	}
}

func TestValidateRejectsActiveModelOutsideModels(t *testing.T) {
	raw := []byte(`{"active_model":"missing","models":{"s":{"driver":"stub","dim":8}}}`)
	if err := Validate(context.Background(), KeyVisual, raw); err == nil {
		t.Fatal("expected active_model validation failure")
	}
}

func TestMaskAndMergeCredential(t *testing.T) {
	raw := []byte(`{"active_model":"s","models":{"s":{"driver":"stub","dim":8,"credential":"sk-1234567890"}}}`)
	masked, err := Mask(raw)
	if err != nil {
		t.Fatalf("mask: %v", err)
	}
	if !strings.Contains(string(masked), "sk-***") || strings.Contains(string(masked), "1234567890") {
		t.Fatalf("credential not masked: %s", masked)
	}

	merged, err := MergeMasked(masked, raw)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	var cfg config
	if err := json.Unmarshal(merged, &cfg); err != nil {
		t.Fatalf("decode merged: %v", err)
	}
	if got := cfg.Models["s"].Credential; got != "sk-1234567890" {
		t.Fatalf("credential not restored: %q", got)
	}
}

func TestValidateOpenAICompatNormalizesEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models", "/compatible-mode/v1/models", "/api/v3/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen-plus"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, ep := range []string{
		srv.URL,
		srv.URL + "/",
		srv.URL + "/v1",
		srv.URL + "/v1/",
		srv.URL + "/compatible-mode/v1/",
		srv.URL + "/api/v3",
		srv.URL + "/api/v3/",
	} {
		raw := []byte(fmt.Sprintf(`{"active_model":"q","models":{"q":{"driver":"openai_compat","endpoint":%q,"model":"qwen-plus"}}}`, ep))
		if err := Validate(context.Background(), KeyLLM, raw); err != nil {
			t.Fatalf("endpoint %q rejected: %v", ep, err)
		}
	}
}
