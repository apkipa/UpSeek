package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"upseek/internal/extractor"
	"upseek/internal/queue"
	"upseek/internal/retry"
	"upseek/internal/subtitle"
)

type fakeRetryExtractor struct {
	err error
}

func (f fakeRetryExtractor) Platform() string                 { return "fake" }
func (f fakeRetryExtractor) Match(rawURL string) bool         { return strings.Contains(rawURL, "fake.test") }
func (f fakeRetryExtractor) SearchTokens(string) []string     { return nil }
func (f fakeRetryExtractor) RenderURL(s string, _ int) string { return s }
func (f fakeRetryExtractor) Analyze(rawURL string) (extractor.IDs, error) {
	return extractor.IDs{Platform: "fake", ExternalID: "1", CanonicalURL: rawURL, RawURL: rawURL}, nil
}
func (f fakeRetryExtractor) Meta(context.Context, extractor.IDs) (extractor.Meta, error) {
	return extractor.Meta{}, f.err
}
func (f fakeRetryExtractor) Streams(context.Context, extractor.IDs) (extractor.Streams, error) {
	return extractor.Streams{}, f.err
}
func (f fakeRetryExtractor) Preview(context.Context, string, int) ([]extractor.PreviewItem, error) {
	return nil, f.err
}
func (f fakeRetryExtractor) Subtitles(context.Context, extractor.IDs) ([]subtitle.Segment, extractor.CCState, error) {
	return nil, extractor.CCUnknown, f.err
}

type capturePublisher struct {
	events []queue.EventMessage
	dones  []queue.DoneMessage
}

func (c *capturePublisher) PublishWork(context.Context, queue.WorkMessage) error { return nil }
func (c *capturePublisher) PublishEvent(_ context.Context, m queue.EventMessage) error {
	c.events = append(c.events, m)
	return nil
}
func (c *capturePublisher) PublishDone(_ context.Context, m queue.DoneMessage) error {
	c.dones = append(c.dones, m)
	return nil
}

func TestProcessWithRequeueBackoffAndExhaustion(t *testing.T) {
	retryErr := retry.After(errors.New("upstream 429"), 45*time.Second)
	reg := extractor.NewRegistry([]extractor.Extractor{fakeRetryExtractor{err: retryErr}}, nil)

	t.Run("requeues via callback without publishing terminal done", func(t *testing.T) {
		pub := &capturePublisher{}
		r := New(nil, pub, reg)
		var gotDelay time.Duration
		wm := queue.WorkMessage{
			TaskID:      101,
			VideoItemID: 7,
			TaskType:    typeFetch,
			Platform:    "fake",
			SourceURL:   "https://fake.test/v/1",
			Attempt:     0,
		}
		if err := r.processWithRequeue(context.Background(), wm, func(d time.Duration) error {
			gotDelay = d
			return nil
		}); err != nil {
			t.Fatalf("processWithRequeue err = %v", err)
		}
		if gotDelay != 45*time.Second {
			t.Fatalf("requeue delay = %v, want 45s", gotDelay)
		}
		if len(pub.dones) != 0 {
			t.Fatalf("expected 0 DoneMessage on requeue, got %+v", pub.dones)
		}
		var sawRetry bool
		for _, e := range pub.events {
			if e.Kind == "retry" && e.Attempt == 1 {
				sawRetry = true
			}
		}
		if !sawRetry {
			t.Fatalf("expected retry event with Attempt=1, got %+v", pub.events)
		}
	})

	t.Run("falls through to terminal done when requeue callback fails", func(t *testing.T) {
		pub := &capturePublisher{}
		r := New(nil, pub, reg)
		wm := queue.WorkMessage{
			TaskID:      102,
			VideoItemID: 7,
			TaskType:    typeFetch,
			Platform:    "fake",
			SourceURL:   "https://fake.test/v/1",
			Attempt:     1,
		}
		if err := r.processWithRequeue(context.Background(), wm, func(time.Duration) error {
			return errors.New("proxy rpc down")
		}); err != nil {
			t.Fatalf("processWithRequeue err = %v", err)
		}
		if len(pub.dones) != 1 || !strings.Contains(pub.dones[0].Error, "requeue failed") {
			t.Fatalf("expected terminal DoneMessage with requeue error, got %+v", pub.dones)
		}
	})

	t.Run("stops retrying once maxWorkAttempts is reached", func(t *testing.T) {
		pub := &capturePublisher{}
		r := New(nil, pub, reg)
		requeueCalled := false
		wm := queue.WorkMessage{
			TaskID:      103,
			VideoItemID: 7,
			TaskType:    typeFetch,
			Platform:    "fake",
			SourceURL:   "https://fake.test/v/1",
			Attempt:     maxWorkAttempts,
		}
		if err := r.processWithRequeue(context.Background(), wm, func(time.Duration) error {
			requeueCalled = true
			return nil
		}); err != nil {
			t.Fatalf("processWithRequeue err = %v", err)
		}
		if requeueCalled {
			t.Fatalf("requeue callback must not be called at maxWorkAttempts=%d", maxWorkAttempts)
		}
		if len(pub.dones) != 1 || !strings.Contains(pub.dones[0].Error, "upstream 429") {
			t.Fatalf("expected terminal DoneMessage, got %+v", pub.dones)
		}
	})
}
