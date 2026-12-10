package agent

import (
	"github.com/heron-ai/heron-engine/internal/trace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// tagSpanEvent names the span an event belongs to.
//
// It is applied in one place — emitAgentEvent — rather than at each of the eight
// tool emit sites, because the value has to match internal/trace exactly: a log
// line, an event payload and a span in GET /api/sessions/{id}/trace are the same
// word, and a second place to write it is a second place to get it wrong.
//
// Only the leaf units get a field. A team turn and an agent turn already carry
// their span id in the event header (team_turn_id / call_turn_id), so repeating it
// in the payload would add a field that can disagree with the header.
func tagSpanEvent(req types.AgentRequest, round int, eventType string, payload map[string]any) map[string]any {
	if payload == nil {
		return payload
	}
	switch eventType {
	case types.EventAgentModelResponse:
		if span := modelSpanID(req, round); span != "" {
			payload["span_id"] = span
		}
	case types.EventToolCallStarted, types.EventToolCallCompleted, types.EventToolCallFailed:
		toolCallID, _ := payload["tool_call_id"].(string)
		if span := toolSpanID(req, toolCallID); span != "" {
			payload["span_id"] = span
		}
	}
	return payload
}

// modelSpanID is the id of one model round inside this call turn.
func modelSpanID(req types.AgentRequest, round int) string {
	return trace.ModelSpanID(trace.AgentSpanID(req.CallTurnID), round)
}

// toolSpanID is the id of one tool call inside this call turn.
func toolSpanID(req types.AgentRequest, toolCallID string) string {
	return trace.ToolSpanID(trace.AgentSpanID(req.CallTurnID), toolCallID)
}
