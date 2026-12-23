package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func dispatchTaskWithItem(t *testing.T, rt *Runtime, sessionID, taskKey, dispatcher, item string) types.TeamCallOutcome {
	t.Helper()
	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: sessionID,
		TeamID:        "dev",
		TaskKey:       taskKey,
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: dispatcher},
		Item:          item,
	})
	require.NoError(t, err)
	return outcome
}

func TestContinuableTasksListsCallerTasksIncludingClosed(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	first := dispatchTaskWithItem(t, rt, session.ID, "repoA-143", "fs:default", "查 A 仓库最近一天的报错数量\n口径：…")
	require.Equal(t, "done", first.Status)
	_, err := rt.CloseTask(context.Background(), types.TaskCatalogSpec{
		FlowSessionID:       session.ID,
		CallerTeamSessionID: "fs:default",
	}, "repoA-143")
	require.NoError(t, err)
	second := dispatchTaskWithItem(t, rt, session.ID, "repoB-207", "fs:default", "修复 B 仓库构建失败")
	require.Equal(t, "done", second.Status)

	text := rt.ContinuableTasks(context.Background(), session.ID, "fs:default")
	require.Contains(t, text, "[可续任务]")
	require.Contains(t, text, "task_key=repoA-143")
	require.Contains(t, text, "task_key=repoB-207")
	require.Contains(t, text, "closed(可重开)")
	require.Contains(t, text, "查 A 仓库最近一天的报错数量")
	require.NotContains(t, text, "口径：", "目标只取首行")
	require.Contains(t, text, "dev finished")
	require.Less(t, strings.Index(text, "repoB-207"), strings.Index(text, "repoA-143"),
		"newest task first")

	require.Empty(t, rt.ContinuableTasks(context.Background(), session.ID, "fs:other"),
		"a caller only sees tasks it dispatched")
}

func TestResolveTaskContinuation(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	dispatchTaskWithItem(t, rt, session.ID, "repoA-143", "fs:default", "查 A 仓库")
	dispatchTaskWithItem(t, rt, session.ID, "repoB-207", "fs:default", "查 B 仓库")

	ctx := context.Background()
	base := types.TaskContinuationSpec{
		FlowSessionID:   session.ID,
		CallerSessionID: "fs:default",
		TeamID:          "dev",
	}

	last, err := rt.ResolveTaskContinuation(ctx, withContinuationRef(base, "last"))
	require.NoError(t, err)
	require.Equal(t, "repoB-207", last, "last picks the most recently active task of the team")

	explicit, err := rt.ResolveTaskContinuation(ctx, withContinuationRef(base, "repoA-143"))
	require.NoError(t, err)
	require.Equal(t, "repoA-143", explicit)

	foreign := withContinuationRef(base, "repoA-143")
	foreign.CallerSessionID = "fs:other"
	_, err = rt.ResolveTaskContinuation(ctx, foreign)
	require.ErrorContains(t, err, "owned by")

	_, err = rt.ResolveTaskContinuation(ctx, withContinuationRef(base, "missing-key"))
	require.ErrorContains(t, err, "not found")

	shared := withContinuationRef(base, "last")
	shared.TeamID = "default"
	_, err = rt.ResolveTaskContinuation(ctx, shared)
	require.ErrorContains(t, err, "lifecycle shared")
}

func withContinuationRef(spec types.TaskContinuationSpec, reference string) types.TaskContinuationSpec {
	spec.Reference = reference
	return spec
}

// The same-team filter exists so a Team does not echo its own earlier answer
// back as input. A continuation of the same task is the exception: its prior
// report is the task's own context, even when it comes from a different flow
// turn (and, for a reopened instance, from another analyze instance).
func TestSelectFlowRecordsSameTaskExemptFromOwnTeamFilter(t *testing.T) {
	spec := types.InputSpec{FlowRecords: []string{"AnalysisReport"}}
	now := time.Now().UTC()
	record := types.SharedRecord{
		RecordID:  "analysis-1",
		Name:      "AnalysisReport",
		Scope:     types.RecordScopeFlow,
		Status:    types.RecordActive,
		CreatedAt: now.Add(-time.Minute),
		Producer: types.ProducerRef{
			TeamID:        "analyze",
			TeamSessionID: "fs:analyze:1",
			FlowTurnID:    "ft-old",
		},
	}
	since := now.Add(-2 * time.Hour)

	unrelated := selectFlowRecordsInContextWithTask([]types.SharedRecord{record}, spec, since, "", "analyze", "ft-new", nil)
	require.Empty(t, unrelated, "an unrelated task does not read the earlier answer as input")

	selected := selectFlowRecordsInContextWithTask([]types.SharedRecord{record}, spec, since, "", "analyze", "ft-new",
		map[string]struct{}{"fs:analyze:1": {}})
	require.Len(t, selected, 1)
	require.Equal(t, "analysis-1", selected[0].RecordID,
		"a task continuation reads the prior instance's report")
}
