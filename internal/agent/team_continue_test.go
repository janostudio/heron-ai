package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// stubContinuationCatalog is both the catalog and the continuation resolver the
// Team tool uses: the Flow runtime is the only implementation in production.
type stubContinuationCatalog struct {
	key string
	err error
	got types.TaskContinuationSpec
}

func (c *stubContinuationCatalog) ListTeams(_ context.Context, _ types.TeamCatalogSpec) ([]types.TeamCatalogEntry, error) {
	return nil, nil
}

func (c *stubContinuationCatalog) ResolveTaskContinuation(_ context.Context, spec types.TaskContinuationSpec) (string, error) {
	c.got = spec
	if c.err != nil {
		return "", c.err
	}
	return c.key, nil
}

func TestTeamToolResolvesContinueOfToTaskKey(t *testing.T) {
	runner := &stubTeamRunner{answer: types.TeamCallOutcome{
		Status:        "done",
		Reply:         "继续完成",
		TaskKey:       "repoA-143",
		TeamSessionID: "fs:dev:1",
	}}
	catalog := &stubContinuationCatalog{key: "repoA-143"}
	tool := NewTeamTool(runner)
	tool.SetCatalog(catalog)

	result, err := tool.Execute(
		callerIdentity("fs", "frontdesk", "fs:frontdesk"),
		map[string]any{
			"subagent_type": "dev",
			"prompt":        "继续看日志，把耗时分布查清楚",
			"description":   "继续查耗时",
			"continue_of":   "last",
		})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, types.TaskContinuationSpec{
		FlowSessionID:   "fs",
		CallerSessionID: "fs:frontdesk",
		TeamID:          "dev",
		Reference:       "last",
	}, catalog.got)

	require.Len(t, runner.specs, 1)
	require.Equal(t, "repoA-143", runner.specs[0].TaskKey,
		"the resolved task_key is what reaches the callee and the queue slot")
	require.Contains(t, result.Content, "task_key=repoA-143")
}

func TestTeamToolRejectsUnresolvedContinueOf(t *testing.T) {
	runner := &stubTeamRunner{}
	catalog := &stubContinuationCatalog{err: fmt.Errorf("task %q was not found in this session", "missing")}
	tool := NewTeamTool(runner)
	tool.SetCatalog(catalog)

	result, err := tool.Execute(
		callerIdentity("fs", "frontdesk", "fs:frontdesk"),
		map[string]any{
			"subagent_type": "dev",
			"prompt":        "继续",
			"description":   "继续",
			"continue_of":   "missing",
		})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "not found")
	require.Empty(t, runner.specs, "a failed resolution must not dispatch anything")
}

func TestTeamToolRejectsConflictingTaskKeyAndContinueOf(t *testing.T) {
	runner := &stubTeamRunner{}
	catalog := &stubContinuationCatalog{key: "repoA-143"}
	tool := NewTeamTool(runner)
	tool.SetCatalog(catalog)

	result, err := tool.Execute(
		callerIdentity("fs", "frontdesk", "fs:frontdesk"),
		map[string]any{
			"subagent_type": "dev",
			"prompt":        "继续",
			"description":   "继续",
			"task_key":      "repoB-207",
			"continue_of":   "repoA-143",
		})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "different tasks")
	require.Empty(t, runner.specs)
}
