package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/trace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func spanTestRequest() types.AgentRequest {
	return types.AgentRequest{FlowSessionID: "fs_test_session", FlowTurnID: "ft_test_turn", CallTurnID: "tt_test_team:answer"}
}

// The event payload and the trace must name the same unit: a grep for the span id
// in the log and in the span list has to return the same word.
func TestTagSpanEventUsesTheAssemblerIDs(t *testing.T) {
	req := spanTestRequest()

	model := tagSpanEvent(req, 2, types.EventAgentModelResponse, map[string]any{})
	require.Equal(t, trace.ModelSpanID("tt_test_team:answer", 2), model["span_id"])

	tool := tagSpanEvent(req, 2, types.EventToolCallCompleted, map[string]any{"tool_call_id": "call_1"})
	require.Equal(t, trace.ToolSpanID("tt_test_team:answer", "call_1"), tool["span_id"])
}

// A team turn and an agent turn already carry their span id in the event header;
// repeating it in the payload would add a field that can disagree.
func TestTagSpanEventLeavesTurnEventsAlone(t *testing.T) {
	payload := tagSpanEvent(spanTestRequest(), 0, types.EventAgentTurnCompleted, map[string]any{})

	require.NotContains(t, payload, "span_id")
}

// No call turn id means no span can be named. An empty string would be a field that
// looks like an answer; absence is the truthful one.
func TestSpanIDsAreEmptyWithoutACallTurn(t *testing.T) {
	req := types.AgentRequest{FlowSessionID: "fs_test_session"}

	require.Empty(t, modelSpanID(req, 1))
	require.Empty(t, toolSpanID(req, "call_1"))

	payload := tagSpanEvent(req, 1, types.EventAgentModelResponse, map[string]any{})
	require.NotContains(t, payload, "span_id")
}
