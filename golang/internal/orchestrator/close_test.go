package orchestrator

import (
	"reflect"
	"testing"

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
