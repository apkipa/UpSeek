package metrics

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNormalizeRoutePreventsHighCardinality(t *testing.T) {
	if got := NormalizeRoute(""); got != "unmatched" {
		t.Fatalf("NormalizeRoute(\"\") = %q, want unmatched", got)
	}
	if got := NormalizeRoute("/api/v1/videos/:id"); got != "/api/v1/videos/:id" {
		t.Fatalf("NormalizeRoute template = %q", got)
	}
}

func TestPrometheusScrapeExposesCustomAndRuntimeMetrics(t *testing.T) {
	ObserveHTTP("GET", "/api/v1/videos/:id", 200, 12*time.Millisecond)
	ObserveHTTP("GET", "", 404, 1*time.Millisecond)
	ObserveHTTP("GET", "/api/v1/tasks/events", 200, 30*time.Minute)
	IncSSEActive()
	defer DecSSEActive()
	ObserveES("recall_subtitles", nil, 8*time.Millisecond)
	ObserveES("upsert_meta", errors.New("boom"), 5*time.Millisecond)
	IncTaskClosed("ASR", "done")
	AddObjGcSwept("deleted", 3)
	IncPubSubReconnect("upseek:events:video")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`upseek_http_requests_total{method="GET",route="/api/v1/videos/:id",status="200"}`,
		`upseek_http_requests_total{method="GET",route="unmatched",status="404"}`,
		`upseek_http_requests_total{method="GET",route="/api/v1/tasks/events",status="200"}`,
		`upseek_http_request_duration_seconds_count{method="GET",route="/api/v1/videos/:id"}`,
		`upseek_sse_active_connections 1`,
		`upseek_es_operations_total{op="recall_subtitles",status="ok"}`,
		`upseek_es_operations_total{op="upsert_meta",status="error"}`,
		`upseek_task_closed_total{outcome="done",task_type="ASR"}`,
		`upseek_objgc_swept_total{outcome="deleted"}`,
		`upseek_pubsub_reconnects_total{channel="upseek:events:video"}`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("scrape output missing %q", want)
		}
	}
	// Long-lived SSE streams must NOT pollute the HTTP latency histogram.
	if strings.Contains(body, `upseek_http_request_duration_seconds_count{method="GET",route="/api/v1/tasks/events"}`) {
		t.Fatalf("SSE stream polluted HTTP duration histogram")
	}
}
