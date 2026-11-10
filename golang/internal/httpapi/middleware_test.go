package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// A panic unwinds through Context.Next, so the access record only survives when
// the logger is the outer middleware and the recovery runs inside it. Without
// this ordering the request that crashed is the one request with no log line.
func TestAccessLogSurvivesPanic(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middlewares()...)
	r.GET("/boom", func(*gin.Context) { panic("kaboom") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	if w.Header().Get("X-Request-Id") == "" {
		t.Fatal("X-Request-Id missing on the response")
	}
	out := buf.String()
	if !strings.Contains(out, "msg=\"http request\"") {
		t.Fatalf("access record missing: %q", out)
	}
	if !strings.Contains(out, "status=500") {
		t.Fatalf("access record lost the 500: %q", out)
	}
	if !strings.Contains(out, "panic recovered") {
		t.Fatalf("panic record missing: %q", out)
	}
}
