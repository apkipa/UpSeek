package vector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestQuerySendsScoreThreshold(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"points":[]}}`))
	}))
	defer srv.Close()

	threshold := 0.55
	if _, err := New(srv.URL).Query(context.Background(), "frames", []float32{1, 0}, nil, 10, &threshold); err != nil {
		t.Fatalf("query: %v", err)
	}
	if got["score_threshold"] != 0.55 {
		t.Fatalf("score_threshold = %#v, want 0.55", got["score_threshold"])
	}
}

func TestQueryOmitsNilScoreThreshold(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"points":[]}}`))
	}))
	defer srv.Close()

	if _, err := New(srv.URL).Query(context.Background(), "frames", []float32{1, 0}, nil, 10, nil); err != nil {
		t.Fatalf("query: %v", err)
	}
	if _, ok := got["score_threshold"]; ok {
		t.Fatalf("score_threshold should be omitted when nil, got %#v", got["score_threshold"])
	}
}

func TestNewForwardsAPIKeyHeader(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"points":[]}}`))
	}))
	defer srv.Close()

	if _, err := New(srv.URL, "qdrant-secret").Query(context.Background(), "frames", []float32{1, 0}, nil, 5, nil); err != nil {
		t.Fatalf("query: %v", err)
	}
	if gotKey != "qdrant-secret" {
		t.Fatalf("api-key header = %q, want qdrant-secret", gotKey)
	}
}
