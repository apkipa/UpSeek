package httpapi

import (
	"context"

	"upseek/internal/providers"
	"upseek/internal/tasks"
)

// fetchDAGNodes materializes the URL_FETCH compute graph: FETCH -> {ASR, SPRITE, VISUAL},
// plus SUMMARY when summary.auto is enabled (DESIGN_v2 §3.2).
func (s *Server) fetchDAGNodes(ctx context.Context, fetchPayload any) []tasks.Node {
	nodes := []tasks.Node{
		{Type: tasks.TypeFetch, Payload: fetchPayload},
		{Type: tasks.TypeASR},
		{Type: tasks.TypeSprite},
		{Type: tasks.TypeVisual},
	}
	if s.summaryAuto(ctx) {
		nodes = append(nodes, tasks.Node{Type: tasks.TypeSummary})
	}
	return nodes
}

// demuxDAGNodes materializes the FILE_UPLOAD compute graph: DEMUX -> {ASR, SPRITE, VISUAL},
// plus SUMMARY when summary.auto is enabled (DESIGN_v2 §3.2).
func (s *Server) demuxDAGNodes(ctx context.Context) []tasks.Node {
	nodes := []tasks.Node{
		{Type: tasks.TypeDemux},
		{Type: tasks.TypeASR},
		{Type: tasks.TypeSprite},
		{Type: tasks.TypeVisual},
	}
	if s.summaryAuto(ctx) {
		nodes = append(nodes, tasks.Node{Type: tasks.TypeSummary})
	}
	return nodes
}

func (s *Server) summaryAuto(ctx context.Context) bool {
	if s.cfg == nil {
		return false
	}
	return s.cfg.Bool(ctx, "summary.auto", "enabled", false) && providers.LLMConfigured(ctx, s.cfg)
}
