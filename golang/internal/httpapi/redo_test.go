package httpapi

import (
	"strings"
	"testing"

	"upseek/internal/tasks"
)

func TestRedoClosuresMatchDesign(t *testing.T) {
	want := map[string]string{
		"visual":  "VISUAL",
		"asr":     "ASR",
		"sprite":  "SPRITE",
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
	if got := strings.Join(redoMediaScope("URL_FETCH"), ","); got != "FETCH,ASR,SPRITE,VISUAL" {
		t.Fatalf("URL_FETCH media scope = %s, want FETCH,ASR,SPRITE,VISUAL", got)
	}
	if got := strings.Join(redoMediaScope("FILE_UPLOAD"), ","); got != "DEMUX,ASR,SPRITE,VISUAL" {
		t.Fatalf("FILE_UPLOAD media scope = %s, want DEMUX,ASR,SPRITE,VISUAL", got)
	}
}

func TestRedoNodesStartWithWaitingDownstream(t *testing.T) {
	cases := []struct {
		name  string
		scope []string
		want  map[string]string
	}{
		{"media_fetch", redoMediaScope("URL_FETCH"), map[string]string{
			tasks.TypeFetch:  tasks.StatusPending,
			tasks.TypeASR:    tasks.StatusWaiting,
			tasks.TypeSprite: tasks.StatusWaiting,
			tasks.TypeVisual: tasks.StatusWaiting,
		}},
		{"media_demux", redoMediaScope("FILE_UPLOAD"), map[string]string{
			tasks.TypeDemux:  tasks.StatusPending,
			tasks.TypeASR:    tasks.StatusWaiting,
			tasks.TypeSprite: tasks.StatusWaiting,
			tasks.TypeVisual: tasks.StatusWaiting,
		}},
		{"visual", redoScopes["visual"], map[string]string{tasks.TypeVisual: tasks.StatusPending}},
		{"asr", redoScopes["asr"], map[string]string{tasks.TypeASR: tasks.StatusPending}},
		{"sprite", redoScopes["sprite"], map[string]string{tasks.TypeSprite: tasks.StatusPending}},
		{"summary", redoScopes["summary"], map[string]string{tasks.TypeSummary: tasks.StatusPending}},
	}
	for _, tc := range cases {
		nodes := redoNodes(tc.scope, map[string]any{"platform": "bilibili"})
		if len(nodes) != len(tc.want) {
			t.Fatalf("%s: %d nodes, want %d", tc.name, len(nodes), len(tc.want))
		}
		if nodes[0].Type != tc.scope[0] {
			t.Fatalf("%s: anchor is %s", tc.name, nodes[0].Type)
		}
		for _, n := range nodes {
			if got := tc.want[n.Type]; got != n.Status {
				t.Fatalf("%s/%s status = %s, want %s", tc.name, n.Type, n.Status, got)
			}
			if n.Type == tasks.TypeFetch && n.Payload == nil {
				t.Fatalf("%s: FETCH payload missing", tc.name)
			}
			if n.Type == tasks.TypeDemux && n.Payload != nil {
				t.Fatalf("%s: DEMUX should not carry fetch payload", tc.name)
			}
		}
	}
}
