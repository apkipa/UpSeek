package orchestrator

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"upseek/internal/queue"
	"upseek/internal/tasks"
)

func TestBuildHotwords(t *testing.T) {
	got := BuildHotwords("何同学", []byte(`["科技","这是一段超过十五个字符的超长标签会被过滤掉","5G",""]`))
	want := []string{"何同学", "科技", "5G"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildHotwords = %#v, want %#v", got, want)
	}
}

func TestIsSettleableAcceptsPendingAndRunningOnly(t *testing.T) {
	if !isSettleable(tasks.StatusPending) || !isSettleable(tasks.StatusRunning) {
		t.Fatal("expected PENDING and RUNNING to be settleable")
	}
	for _, st := range []string{tasks.StatusWaiting, tasks.StatusDone, tasks.StatusFailed, tasks.StatusCancelled} {
		if isSettleable(st) {
			t.Fatalf("status %q must not be settleable", st)
		}
	}
}

func TestPayloadString(t *testing.T) {
	if got := payloadString([]byte(`{"space":"wemm_2b_2048d"}`), "space"); got != "wemm_2b_2048d" {
		t.Fatalf("payloadString = %q", got)
	}
	if got := payloadString(nil, "space"); got != "" {
		t.Fatalf("empty payload got %q", got)
	}
}

func TestDecodeVisualPointsStreamRoundTrip(t *testing.T) {
	want := []queue.VisualClusterPoint{
		{
			ID:         "p1",
			Vector:     []float32{0.1, -0.25, 0.5},
			FrameCount: 3,
			RepSec:     12.5,
			Intervals:  []queue.VisualInterval{{StartSec: 12.0, EndSec: 14.0}},
		},
		{
			ID:         "p2",
			Vector:     []float32{-0.3, 0.4, 0.0},
			FrameCount: 1,
			RepSec:     25.0,
			Intervals: []queue.VisualInterval{
				{StartSec: 25.0, EndSec: 25.5},
				{StartSec: 28.0, EndSec: 29.0},
			},
		},
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	got, err := decodeVisualPointsStream(bytes.NewReader(raw), 1<<20, len(want))
	if err != nil {
		t.Fatalf("decodeVisualPointsStream: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded points mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}

	emptyGot, err := decodeVisualPointsStream(strings.NewReader("[]"), 1024, 0)
	if err != nil || len(emptyGot) != 0 {
		t.Fatalf("empty array: got (%#v, %v)", emptyGot, err)
	}

	nullGot, err := decodeVisualPointsStream(strings.NewReader("null"), 1024, -1)
	if err != nil || nullGot != nil {
		t.Fatalf("null json: got (%#v, %v)", nullGot, err)
	}
}

func TestDecodeVisualPointsStreamRejectsOversized(t *testing.T) {
	pt := queue.VisualClusterPoint{
		ID:     "oversized",
		Vector: make([]float32, 256),
	}
	raw, err := json.Marshal([]queue.VisualClusterPoint{pt, pt})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	limit := int64(len(raw) / 2)
	if _, err := decodeVisualPointsStream(bytes.NewReader(raw), limit, 2); err == nil {
		t.Fatalf("expected error for stream larger than %d bytes", limit)
	} else if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected 'exceeds' in error, got: %v", err)
	}
}
