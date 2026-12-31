package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The Record tool must read through the runtime's own session writer: its
// replay is already charged by that writer, and giving the tool a second
// writer added a second full copy of the same session to the shared budget.
func TestRecordToolSharesRuntimeSessionWriterCharge(t *testing.T) {
	_, flowPath, definitions := fixtureConfigRoot(t, t.TempDir())
	workspaceRoot := t.TempDir()
	store := types.NewDefinitionStore(definitions, filepath.Dir(flowPath), flowPath)

	bundle, err := BuildRuntime(context.Background(), store, &inertModel{}, workspaceRoot, "error")
	require.NoError(t, err)
	t.Cleanup(func() { _ = bundle.Close() })

	ctx := context.Background()
	sessionID := "fs_record_budget"
	_, err = bundle.Sessions.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload:     map[string]any{"session": map[string]any{"id": sessionID}},
	})
	require.NoError(t, err)

	_, err = bundle.Sessions.Replay(ctx, sessionID)
	require.NoError(t, err)
	budget := storage.DefaultMemoryBudget()
	before := budget.Used()
	require.Greater(t, before, int64(0), "the runtime writer's replay must be charged")

	scopeCtx := types.WithToolScope(ctx, types.ToolScope{
		AgentID:       "helper",
		TeamID:        "main",
		FlowSessionID: sessionID,
	})
	result, err := bundle.ToolExecutor.Execute(scopeCtx, agent.RecordToolName, map[string]any{"layer": "flow"})
	require.NoError(t, err)
	require.True(t, result.Success, "record tool failed: %s", result.Error)

	require.Equal(t, before, budget.Used(), "the Record tool must reuse the runtime writer's replay charge")
}
