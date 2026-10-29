package httpapi

import (
	"strings"
	"testing"

	"upseek/internal/tasks"
)

func TestRedoClosuresMatchDesign(t *testing.T) {
	want := map[string]string{
		"media":   "MEDIA,FRAMES,ASR,VISUAL,INDEX",
		"visual":  "FRAMES,VISUAL",
		"asr":     "ASR,INDEX",
		"index":   "INDEX",
		"summary": "SUMMARY",
	}
	if len(want) != len(redoScopes) {
		t.Fatalf("scope count = %d, want %d", len(redoScopes), len(want))
	}
	for target, joined := range want {
		scope, ok := redoScopes[target]
		if !ok {
			t.Fatalf("missing target %q", target)
		}
		if got := strings.Join(scope, ","); got != joined {
			t.Fatalf("%s scope = %s, want %s", target, got, joined)
		}
	}
}

func TestRedoNodesStartWithWaitingDownstream(t *testing.T) {
	cases := []struct {
		target string
		want   map[string]string
	}{
		{"media", map[string]string{
			"MEDIA": tasks.StatusPending, "FRAMES": tasks.StatusWaiting, "ASR": tasks.StatusWaiting,
			"VISUAL": tasks.StatusWaiting, "INDEX": tasks.StatusWaiting,
		}},
		{"visual", map[string]string{"FRAMES": tasks.StatusPending, "VISUAL": tasks.StatusWaiting}},
		{"asr", map[string]string{"ASR": tasks.StatusPending, "INDEX": tasks.StatusWaiting}},
		{"index", map[string]string{"INDEX": tasks.StatusPending}},
		{"summary", map[string]string{"SUMMARY": tasks.StatusPending}},
	}
	for _, tc := range cases {
		nodes := redoNodes(redoScopes[tc.target], map[string]any{"driver": "fetch"})
		if len(nodes) != len(tc.want) {
			t.Fatalf("%s: %d nodes, want %d", tc.target, len(nodes), len(tc.want))
		}
		if nodes[0].Type != redoScopes[tc.target][0] {
			t.Fatalf("%s: anchor is %s", tc.target, nodes[0].Type)
		}
		for _, n := range nodes {
			if got := tc.want[n.Type]; got != n.Status {
				t.Fatalf("%s/%s status = %s, want %s", tc.target, n.Type, n.Status, got)
			}
			if n.Type == tasks.TypeMedia && n.Payload == nil {
				t.Fatalf("%s: MEDIA payload missing", tc.target)
			}
		}
	}
}
