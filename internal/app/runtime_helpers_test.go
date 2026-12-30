package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The durable Team task's ToolResult is what teamResultSignal reads back: the
// record names have to survive the round trip through the tool result, both
// from the structured metadata the Team tool writes and from the text footer
// an older result carried.
func TestTeamResultSignalReadsRecordsFromTaskResult(t *testing.T) {
	// The ToolResult the Team tool hands the durable task: reply text with the
	// record footer, plus the structured metadata the tool writes.
	result := &types.ToolResult{
		Success: true,
		Content: "验收通过\n\n(records: TestDecision, AcceptanceReport)\n\n(handle: task_key=rsi-d2 team_session_id=fs:check:1)",
		Metadata: map[string]any{
			"status":          "done",
			"team_id":         "check",
			"task_key":        "rsi-d2",
			"team_session_id": "fs:check:1",
			"records":         []string{"TestDecision", "AcceptanceReport"},
		},
	}
	signal := teamResultSignal(types.ToolTask{
		ID:        "task-1",
		Status:    types.ToolTaskCompleted,
		Arguments: map[string]any{"team_id": "check", "caller_team": "default", "call_id": "coordinator"},
		Result:    result,
	})
	require.Equal(t, []string{"TestDecision", "AcceptanceReport"}, signal.Records,
		"records must reach the flow signal so the caller's todo can be settled")
	require.Equal(t, "done", signal.Status)
	require.Contains(t, signal.Reply, "验收通过")

	// An older result with only the "(records: A, B)" footer is still read.
	footer := &types.ToolResult{
		Success: true,
		Content: "验收通过\n\n(records: TestDecision, AcceptanceReport)\n\n(handle: task_key=t team_session_id=fs:check:1)",
	}
	signal = teamResultSignal(types.ToolTask{
		ID:        "task-2",
		Status:    types.ToolTaskCompleted,
		Arguments: map[string]any{"team_id": "check", "caller_team": "default", "call_id": "coordinator"},
		Result:    footer,
	})
	require.Equal(t, []string{"TestDecision", "AcceptanceReport"}, signal.Records)

	// The legacy JSON envelope still carries them too.
	envelope := &types.ToolResult{Success: true, Content: `{"status":"done","reply":"通过","records":["TestDecision"]}`}
	signal = teamResultSignal(types.ToolTask{
		ID:        "task-3",
		Status:    types.ToolTaskCompleted,
		Arguments: map[string]any{"team_id": "check", "caller_team": "default", "call_id": "coordinator"},
		Result:    envelope,
	})
	require.Equal(t, []string{"TestDecision"}, signal.Records)

	// Metadata wins over the footer when both are present.
	both := &types.ToolResult{
		Success:  true,
		Content:  "通过\n\n(records: FooterName)",
		Metadata: map[string]any{"status": "done", "records": []string{"MetaName"}},
	}
	signal = teamResultSignal(types.ToolTask{
		ID:        "task-4",
		Status:    types.ToolTaskCompleted,
		Arguments: map[string]any{"team_id": "check", "caller_team": "default", "call_id": "coordinator"},
		Result:    both,
	})
	require.Equal(t, []string{"MetaName"}, signal.Records)
}

// A result with no records at all yields an empty list, not an error.
func TestTeamResultSignalWithoutRecordsIsEmpty(t *testing.T) {
	signal := teamResultSignal(types.ToolTask{
		ID:        "task-5",
		Status:    types.ToolTaskCompleted,
		Arguments: map[string]any{"team_id": "check", "caller_team": "default", "call_id": "coordinator"},
		Result:    &types.ToolResult{Success: true, Content: "只是回答"},
	})
	require.Empty(t, signal.Records)
	require.Equal(t, "只是回答", signal.Reply)
}
