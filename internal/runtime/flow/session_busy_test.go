package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A background TeamRun task is work for the session even when no user-facing
// FlowTurn is running: status, recovery and the single busy predicate must all
// agree instead of reporting idle while a Team is executing.
func TestSessionBusyCountsBackgroundTeamTask(t *testing.T) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	tasks := &memoryTaskStore{tasks: []types.ToolTask{{
		ID:            "task-team",
		FlowSessionID: "fs-busy",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
	}}}
	rt.SetTaskStore(tasks)
	writeFlowSession(t, rt, types.FlowSession{
		ID:        "fs-busy",
		FlowID:    "test-flow",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-time.Minute),
	})

	require.True(t, rt.SessionBusy(ctx, "fs-busy"))
	recovery, err := rt.RecoveryStatus(ctx, "fs-busy")
	require.NoError(t, err)
	require.True(t, recovery.Running)
	require.Equal(t, types.SessionRunning, recovery.Session.Status, "status reports running while a Team task runs")
	status, err := rt.Status(ctx, "fs-busy")
	require.NoError(t, err)
	require.Equal(t, types.SessionRunning, status.Status)

	tasks.tasks[0].Status = types.ToolTaskCompleted
	require.False(t, rt.SessionBusy(ctx, "fs-busy"))
	recovery, err = rt.RecoveryStatus(ctx, "fs-busy")
	require.NoError(t, err)
	require.False(t, recovery.Running)
	require.Equal(t, types.SessionIdle, recovery.Session.Status)
}

func TestSessionBusyCountsExecutingTeamRound(t *testing.T) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	writeFlowSession(t, rt, types.FlowSession{
		ID:        "fs-busy-round",
		FlowID:    "test-flow",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-time.Minute),
	})

	require.True(t, rt.tryMarkTeamBusySeq("fs-busy-round", "coding", 1))
	require.True(t, rt.SessionBusy(ctx, "fs-busy-round"), "an executing Team round counts as running")
	rt.clearTeamBusySeq("fs-busy-round", "coding", 1)
	require.False(t, rt.SessionBusy(ctx, "fs-busy-round"))
}

type countingTaskStore struct {
	memoryTaskStore
	listCalls int
}

func (s *countingTaskStore) List(ctx context.Context) ([]types.ToolTask, error) {
	s.listCalls++
	return s.memoryTaskStore.List(ctx)
}

// The session list asks about every row at once: one pass over the task store
// has to answer for all of them rather than one scan per session.
func TestBusySessionsAnswersWholeListInOneScan(t *testing.T) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	tasks := &countingTaskStore{memoryTaskStore: memoryTaskStore{tasks: []types.ToolTask{
		{ID: "task-team", FlowSessionID: "fs-busy", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskRunning},
		{ID: "task-done", FlowSessionID: "fs-idle", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskCompleted},
	}}}
	rt.SetTaskStore(tasks)
	for _, id := range []string{"fs-busy", "fs-idle"} {
		writeFlowSession(t, rt, types.FlowSession{
			ID:        id,
			FlowID:    "test-flow",
			Status:    types.SessionIdle,
			CreatedAt: time.Now().UTC().Add(-time.Minute),
		})
	}

	busy := rt.BusySessions(ctx, []string{"fs-busy", "fs-idle", "fs-unknown"})
	require.True(t, busy["fs-busy"])
	require.False(t, busy["fs-idle"])
	require.False(t, busy["fs-unknown"])
	require.Equal(t, 1, tasks.listCalls, "the whole list is answered by one task scan")
}
