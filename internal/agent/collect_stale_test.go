package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestCollectEntryMarksAcknowledgedTeamResultStale(t *testing.T) {
	stale := collectEntry("h-1", &types.ToolTask{
		ID:           "task-1",
		ToolName:     TeamRunToolName,
		Status:       types.ToolTaskCompleted,
		Acknowledged: true,
		Result:       &types.ToolResult{Content: "old conclusion"},
	})
	require.Equal(t, true, stale["stale"])
	require.Contains(t, stale["note"], "不代表当前进展")

	fresh := collectEntry("h-2", &types.ToolTask{
		ID:       "task-2",
		ToolName: TeamRunToolName,
		Status:   types.ToolTaskCompleted,
		Result:   &types.ToolResult{Content: "current conclusion"},
	})
	_, hasStale := fresh["stale"]
	require.False(t, hasStale)
}
