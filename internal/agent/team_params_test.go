package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Dispatch parameters are the caller's own values, handed over with the call:
// they have to reach the callee as passed, and survive the durable-task round
// trip the same way task_key does — a restart must not drop what the dispatch
// told the Team to do.
func TestTeamToolForwardsDispatchParams(t *testing.T) {
	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "改完了"}}
	tool := NewTeamTool(runner)

	_, err := tool.Execute(
		callerIdentity("fs", "dev-lead", "fs:dev-lead"),
		map[string]any{
			"subagent_type": "dev",
			"prompt":        "改 A 仓库的登录 bug",
			"task_key":      "repoA-143",
			"params": map[string]any{
				"worktree_action": "acquire_branch",
				"repo":            "repo-a",
				"task":            "repoA-143",
				"branch":          "feat/123-slug",
			},
		})
	require.NoError(t, err)

	require.Len(t, runner.specs, 1)
	require.Equal(t, map[string]string{
		"worktree_action": "acquire_branch",
		"repo":            "repo-a",
		"task":            "repoA-143",
		"branch":          "feat/123-slug",
	}, runner.specs[0].DispatchParams)
}

func TestTeamRunArgumentsKeepDispatchParamsAcrossRestart(t *testing.T) {
	spec := types.TeamCallSpec{
		FlowSessionID: "fs",
		CallerTeam:    "dev-lead",
		TeamID:        "dev",
		CallID:        "code",
		AgentTurnID:   "at-1",
		TaskKey:       "repoA-143",
		Item:          "改 A 仓库的登录 bug",
		DispatchParams: map[string]string{
			"worktree_action": "acquire_branch",
			"branch":          "feat/123-slug",
		},
	}

	arguments := teamRunArguments(spec)

	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "改完了"}}
	dispatcher := NewTeamTaskDispatcher(NewTeamTool(runner), nil)
	_, err := dispatcher.Execute(context.Background(), TeamRunToolName, arguments)
	require.NoError(t, err)

	require.Len(t, runner.specs, 1)
	require.Equal(t, map[string]string{
		"worktree_action": "acquire_branch",
		"branch":          "feat/123-slug",
	}, runner.specs[0].DispatchParams)
}

func TestStringMapParamSkipsContainersAndKeepsText(t *testing.T) {
	got := stringMapParam(map[string]any{"params": map[string]any{
		"branch": "feat/123-slug",
		"count":  float64(2),
		"nested": map[string]any{"no": "text"},
	}}, "params")
	require.Equal(t, map[string]string{"branch": "feat/123-slug", "count": "2"}, got)
	require.Nil(t, stringMapParam(map[string]any{}, "params"))
}
