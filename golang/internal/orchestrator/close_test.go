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

func TestPayloadStringAndOutKeys(t *testing.T) {
	if got := payloadString([]byte(`{"space":"wemm_2b_2048d"}`), "space"); got != "wemm_2b_2048d" {
		t.Fatalf("payloadString = %q", got)
	}
	if got := payloadString(nil, "space"); got != "" {
		t.Fatalf("empty payload got %q", got)
	}

	out := allocateOutKeys(tasks.TypeFetch, 42, 7)
	if !strings.HasPrefix(out.Video, "videos/42/video_") || !strings.HasPrefix(out.Avatar, "avatars/7/avatar_") {
		t.Fatalf("unexpected allocated outKeys: %+v", out)
	}
	raw, err := json.Marshal(map[string]any{"out_keys": out})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	parsed := extractOutKeys(raw)
	if !reflect.DeepEqual(parsed, out) {
		t.Fatalf("extractOutKeys = %+v, want %+v", parsed, out)
	}

	stale := unpinnedWrittenKeys(out, []string{out.Video, "videos/42/video_stale.m4s"})
	if !reflect.DeepEqual(stale, []string{"videos/42/video_stale.m4s"}) {
		t.Fatalf("unpinnedWrittenKeys = %v", stale)
	}

	rowGen2 := &tasks.Row{ID: 9, Payload: []byte(`{"dispatch_gen":2}`)}
	if !isStaleGen(rowGen2, 1) || !isStaleGen(rowGen2, 0) {
		t.Fatal("expected gen 1 and gen 0 to be rejected against row dispatch_gen=2")
	}
	if isStaleGen(rowGen2, 2) {
		t.Fatal("expected matching dispatch_gen=2 to pass fencing")
	}
}

func TestVisualPointsBinaryStreamRoundTripAndOversize(t *testing.T) {
	want := []queue.VisualClusterPoint{
		{
			Vector:     []float32{0.1, -0.25, 0.5},
			FrameCount: 3,
			RepSec:     12.5,
			Intervals:  []queue.VisualInterval{{StartSec: 12.0, EndSec: 14.0}},
		},
		{
			Vector:     []float32{-0.3, 0.4, 0.0},
			FrameCount: 1,
			RepSec:     25.0,
			Intervals: []queue.VisualInterval{
				{StartSec: 25.0, EndSec: 25.5},
				{StartSec: 28.0, EndSec: 29.0},
			},
		},
	}
	var buf bytes.Buffer
	if err := queue.WriteVisualPoints(&buf, want, 3); err != nil {
		t.Fatalf("WriteVisualPoints: %v", err)
	}
	raw := buf.Bytes()

	got, dim, err := queue.ReadVisualPoints(bytes.NewReader(raw), 1<<20)
	if err != nil {
		t.Fatalf("ReadVisualPoints: %v", err)
	}
	if dim != 3 || !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded points mismatch (dim=%d):\ngot:  %#v\nwant: %#v", dim, got, want)
	}

	limit := int64(len(raw) / 2)
	if _, _, err := queue.ReadVisualPoints(bytes.NewReader(raw), limit); err == nil {
		t.Fatalf("expected error for stream larger than %d bytes", limit)
	} else if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected 'exceeds' in error, got: %v", err)
	}
}
