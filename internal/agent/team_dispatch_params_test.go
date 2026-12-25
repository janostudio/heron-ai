package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func dispatchTestContext() context.Context {
	return withSpawnIdentity(context.Background(), types.AgentConfig{}, types.AgentRequest{
		FlowSessionID: "fs-dispatch",
		TeamSessionID: "fs-dispatch:dev",
		TeamID:        "dev",
	})
}

func TestTeamToolRejectsMissingRequiredDispatchParams(t *testing.T) {
	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "ok"}}
	tool := NewTeamTool(runner)
	tool.SetCatalog(&stubCatalog{entries: []types.TeamCatalogEntry{
		{TeamID: "coding", RequiredParams: []string{"branch", "query"}},
	}})

	ctx := dispatchTestContext()
	result, err := tool.Execute(ctx, map[string]any{
		"subagent_type": "coding",
		"prompt":        "修问题",
		"description":   "派活",
		"params":        map[string]any{"repo": "heron-ai"},
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `team "coding" requires dispatch params: branch, query`)
	require.Empty(t, runner.specs, "dispatch must be rejected before the callee starts")

	// An intentional empty value counts as provided.
	result, err = tool.Execute(ctx, map[string]any{
		"subagent_type": "coding",
		"prompt":        "修问题",
		"description":   "派活",
		"params":        map[string]any{"branch": "feat/x", "query": ""},
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, runner.specs, 1)
	require.Equal(t, "feat/x", runner.specs[0].DispatchParams["branch"])
	require.Equal(t, "", runner.specs[0].DispatchParams["query"])
}

func TestTeamToolSkipsDispatchParamCheckWithoutCatalog(t *testing.T) {
	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "ok"}}
	tool := NewTeamTool(runner)
	result, err := tool.Execute(dispatchTestContext(), map[string]any{
		"subagent_type": "coding",
		"prompt":        "修问题",
		"description":   "派活",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, runner.specs, 1)
}
