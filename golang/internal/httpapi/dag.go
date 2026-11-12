package httpapi

import (
	"context"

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
	return s.cfg.Bool(ctx, "summary.auto", "enabled", false)
}
