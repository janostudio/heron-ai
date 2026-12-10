package model

import (
	"context"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// traceFields returns the correlation fields the caller's context carries.
//
// A provider is handed a model config and a message list; nothing in that shape
// says which session the call belongs to. Without these fields a timeout line
// answers "some model timed out" and the question that matters — which turn, for
// which agent — stays open. The agent loop already publishes the scope for tools
// (types.ToolScope), so reading it here costs nothing and needs no new plumbing.
func traceFields(ctx context.Context) map[string]any {
	scope, ok := types.ToolScopeFromContext(ctx)
	if !ok {
		return nil
	}
	fields := make(map[string]any, 3)
	if scope.FlowSessionID != "" {
		fields["flow_session_id"] = scope.FlowSessionID
	}
	if scope.AgentID != "" {
		fields["agent_id"] = scope.AgentID
	}
	if scope.TeamID != "" {
		fields["team_id"] = scope.TeamID
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// withTrace merges a log line's own fields with the caller's correlation fields.
// The call's own fields win on a name clash: they are the more specific statement
// about what failed, and a correlation field never needs to be overridden.
func withTrace(ctx context.Context, fields map[string]any) map[string]any {
	trace := traceFields(ctx)
	if len(trace) == 0 {
		return fields
	}
	if fields == nil {
		return trace
	}
	out := make(map[string]any, len(fields)+len(trace))
	for key, value := range trace {
		out[key] = value
	}
	for key, value := range fields {
		out[key] = value
	}
	return out
}
