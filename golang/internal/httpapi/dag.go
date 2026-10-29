package httpapi

import (
	"context"
	"encoding/json"

	"upseek/internal/tasks"
)

// dagNodes materializes the ingest graph. With summary.auto enabled the SUMMARY
// node is baked into the same record and waits for VISUAL and INDEX.
func (s *Server) dagNodes(ctx context.Context, mediaPayload any) []tasks.Node {
	nodes := []tasks.Node{
		{Type: tasks.TypeMedia, Payload: mediaPayload},
		{Type: tasks.TypeFrames},
		{Type: tasks.TypeASR},
		{Type: tasks.TypeVisual},
		{Type: tasks.TypeIndex},
	}
	if s.summaryAuto(ctx) {
		nodes = append(nodes, tasks.Node{Type: tasks.TypeSummary})
	}
	return nodes
}

func (s *Server) summaryAuto(ctx context.Context) bool {
	raw, err := s.cfg.Get(ctx, "summary.auto")
	if err != nil {
		return false
	}
	var m struct {
		Enabled bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	return m.Enabled
}
