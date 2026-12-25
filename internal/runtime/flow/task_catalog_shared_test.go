package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The Team tool returns a task_key for a background dispatch; when the target
// is a shared team there is no isolated instance for the catalog to fold, so
// the durable task record has to answer the status/list/tree queries.
func TestTaskCatalogListsSharedTeamDispatch(t *testing.T) {
	rt, store := newLedgerRuntime(t)
	ctx := context.Background()
	require.NoError(t, store.Save(ctx, types.ToolTask{
		ID:            "task-shared-1",
		FlowSessionID: "fs-shared-task",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments: map[string]any{
			"team_id":  "analyze",
			"task_key": "nightly-report",
			"dispatched_by": map[string]any{
				"team_session_id": "fs-shared-task:front",
			},
		},
	}))

	spec := types.TaskCatalogSpec{FlowSessionID: "fs-shared-task", CallerTeamSessionID: "fs-shared-task:front"}
	tasks, err := rt.ListTasks(ctx, spec)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "nightly-report", tasks[0].TaskKey)
	require.Equal(t, "analyze", tasks[0].TeamID)
	require.Equal(t, "fs-shared-task:analyze", tasks[0].TeamSessionID)
	require.Equal(t, types.SessionRunning, tasks[0].Status)

	info, err := rt.GetTask(ctx, spec, "nightly-report")
	require.NoError(t, err)
	require.Equal(t, types.SessionRunning, info.Status)

	_, err = rt.GetTask(ctx, types.TaskCatalogSpec{
		FlowSessionID: "fs-shared-task", CallerTeamSessionID: "fs-shared-task:other",
	}, "nightly-report")
	require.Error(t, err, "另一个实例派发的任务不该被查到")

	_, err = rt.CloseTask(ctx, spec, "nightly-report")
	require.ErrorContains(t, err, "shared team")

	require.NoError(t, store.Save(ctx, types.ToolTask{
		ID:            "task-shared-1",
		FlowSessionID: "fs-shared-task",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskCompleted,
		Arguments: map[string]any{
			"team_id":  "analyze",
			"task_key": "nightly-report",
			"dispatched_by": map[string]any{
				"team_session_id": "fs-shared-task:front",
			},
		},
	}))
	info, err = rt.GetTask(ctx, spec, "nightly-report")
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, info.Status, "任务完成后句柄状态要变成已完成")
}
