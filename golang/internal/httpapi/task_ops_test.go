package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"upseek/internal/progress"
)

func TestValidCleanupScope(t *testing.T) {
	if !isValidCleanupScope("done") || !isValidCleanupScope("all") {
		t.Fatal("expected done and all to be valid cleanup scopes")
	}
	for _, invalid := range []string{"", "processing", "running", "failed"} {
		if isValidCleanupScope(invalid) {
			t.Fatalf("expected %q to be rejected", invalid)
		}
	}
}

func TestRouterBuildsWithoutConflictAndStreamsTaskEvents(t *testing.T) {
	hub := progress.NewHub()
	srv := &Server{hub: hub}
	// Ensure Gin radix tree builds cleanly with /tasks/events + /tasks/:group_id/logs.
	_ = srv.Router()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/tasks/events", srv.taskEvents)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		r.ServeHTTP(rec, req)
		close(done)
	}()

	// Wait briefly for subscription + ready frame, then publish a burst of updates.
	time.Sleep(25 * time.Millisecond)
	hub.Publish(42)
	hub.Publish(43)
	hub.Publish(44)
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: ready\n") {
		t.Fatalf("expected ready SSE frame, got %q", body)
	}
	// Three rapid publishes within 150ms should coalesce into 1 immediate change frame before cancel.
	if got := strings.Count(body, "event: change\n"); got != 1 {
		t.Fatalf("coalesced change frames = %d, want 1; body:\n%s", got, body)
	}
}

func TestAggregateStatusPartialSupersedeAndOrphan(t *testing.T) {
	current := map[string]uint64{
		"10:FETCH":   1,
		"10:SPRITE":  3, // still active head in group 1
		"10:SUMMARY": 9, // superseded by newer group 2
	}
	g := &taskGroupView{
		GroupID:     1,
		VideoItemID: 10,
		hasVideo:    true,
		Members: []taskMemberView{
			{ID: 1, Type: "FETCH", Status: "DONE"},
			{ID: 3, Type: "SPRITE", Status: "FAILED"},
			{ID: 5, Type: "SUMMARY", Status: "FAILED"},
		},
	}
	if got := aggregateStatus(g, current); got != "failed_retryable" {
		t.Fatalf("partial supersede status = %q, want failed_retryable", got)
	}

	// Once SPRITE is also superseded, the group becomes non-retryable "failed".
	current["10:SPRITE"] = 12
	if got := aggregateStatus(g, current); got != "failed" {
		t.Fatalf("full supersede status = %q, want failed", got)
	}

	// Orphaned group whose video_item was deleted cannot be retried.
	current["10:SPRITE"] = 3
	g.hasVideo = false
	if got := aggregateStatus(g, current); got != "failed" {
		t.Fatalf("orphan group status = %q, want failed", got)
	}
}

func TestStrictBatchRequestDecodingRejectsUnknownAndNullVideoID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{}
	r := gin.New()
	r.POST("/cleanup", srv.cleanupTasks)
	r.POST("/retry-failed", srv.retryFailedTasks)

	badBodies := []struct {
		path string
		body string
	}{
		{"/cleanup", `{"scope":"all","video_id":42}`},
		{"/cleanup", `{"scope":"all","video_item_id":null}`},
		{"/cleanup", `   `},
		{"/retry-failed", `{"video_id":42}`},
		{"/retry-failed", `{"video_item_id":null}`},
	}
	for _, tc := range badBodies {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s body=%s status=%d, want 400", tc.path, tc.body, rec.Code)
		}
	}
}
