package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func pendingTestRuntime(t *testing.T, tasks ...types.ToolTask) *Runtime {
	t.Helper()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	rt.SetTaskStore(&memoryTaskStore{tasks: tasks})
	return rt
}

func taskFromTurn(sessionID, agentTurnID string) types.ToolTask {
	return types.ToolTask{
		ID:            "task-" + agentTurnID,
		FlowSessionID: sessionID,
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments: map[string]any{
			"caller_team":   "frontdesk",
			"agent_turn_id": agentTurnID,
		},
	}
}

// A call dispatched by an earlier turn is that turn's work: the entry Team runs
// every turn, so scoping only by caller Team made an answer wait on work it did
// not dispatch.
func TestPendingTeamCallIgnoresEarlierTurnDispatch(t *testing.T) {
	const sessionID = "fs-pending-scope"
	rt := pendingTestRuntime(t, taskFromTurn(sessionID, "tt_earlier:receptionist"))
	results := []types.TeamTurnResult{{Turn: types.TeamTurn{ID: "tt_now", TeamID: "frontdesk"}}}

	require.False(t, rt.hasPendingTeamCallFor(context.Background(), sessionID, results),
		"a task dispatched by an earlier turn is not this turn's pending work")
}

// A call this turn dispatched keeps the turn a progress report until it returns.
func TestPendingTeamCallCountsThisTurnDispatch(t *testing.T) {
	const sessionID = "fs-pending-scope"
	rt := pendingTestRuntime(t, taskFromTurn(sessionID, "tt_now:receptionist"))
	results := []types.TeamTurnResult{{Turn: types.TeamTurn{ID: "tt_now", TeamID: "frontdesk"}}}

	require.True(t, rt.hasPendingTeamCallFor(context.Background(), sessionID, results))
}

// Tasks recorded before agent_turn_id existed keep the caller-Team scope.
func TestPendingTeamCallFallsBackToCallerScope(t *testing.T) {
	const sessionID = "fs-pending-scope"
	legacy := types.ToolTask{
		ID:            "task-legacy",
		FlowSessionID: sessionID,
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments:     map[string]any{"caller_team": "frontdesk"},
	}
	rt := pendingTestRuntime(t, legacy)
	results := []types.TeamTurnResult{{Turn: types.TeamTurn{ID: "tt_now", TeamID: "frontdesk"}}}
	require.True(t, rt.hasPendingTeamCallFor(context.Background(), sessionID, results))

	other := &types.TeamTurnResult{Turn: types.TeamTurn{ID: "tt_now", TeamID: "dev-lead"}}
	require.False(t, rt.hasPendingTeamCallFor(context.Background(), sessionID, []types.TeamTurnResult{*other}))
}
