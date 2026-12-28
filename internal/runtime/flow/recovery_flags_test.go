package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// recoveryFlagsFixture builds a runtime with one session per case: settled,
// a Team turn left unfinished, an old-format record with no recovery events,
// busy (running in this process), and waiting.
func recoveryFlagsFixture(t *testing.T) (*Runtime, storage.SessionWriter, map[string]string) {
	t.Helper()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Minute)

	ids := map[string]string{
		"settled": "fs-rf-settled",
		"team":    "fs-rf-team",
		"legacy":  "fs-rf-legacy",
		"busy":    "fs-rf-busy",
		"waiting": "fs-rf-waiting",
	}
	created := func(id string) {
		writeFlowSession(t, rt, types.FlowSession{
			ID: id, FlowID: "test-flow", Status: types.SessionIdle,
			CreatedAt: now, UpdatedAt: now,
		})
	}
	appendEvent := func(id string, event storage.SessionEvent) {
		event.FlowSessionID = id
		require.NoError(t, appendTestEvent(writer, id, event))
	}

	// 1. settled: a user turn that started and ended normally.
	created(ids["settled"])
	appendEvent(ids["settled"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": "hello"},
	})
	appendEvent(ids["settled"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"awaiting": string(types.AwaitingUser)},
	})

	// 2. team: a FlowTurn plus a TeamTurn that started and never ended.
	created(ids["team"])
	appendEvent(ids["team"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_2"},
		Payload:     map[string]any{"input": "dispatch"},
	})
	appendEvent(ids["team"], storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowTurnID: "ft_2", TeamSessionID: ids["team"] + ":worker:1",
			TeamTurnID: "tt_2", TeamID: "worker",
		},
		Payload: map[string]any{"input": "dispatch"},
	})

	// 3. legacy: only the session record, no recovery events at all.
	created(ids["legacy"])

	// 4. busy: an executing Team round for this process (SessionBusy short-cell).
	created(ids["busy"])
	appendEvent(ids["busy"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_4"},
		Payload:     map[string]any{"input": "running"},
	})
	require.True(t, rt.tryMarkTeamBusySeq(ids["busy"], "worker", 1))

	// 5. waiting: a FlowTurn that ended awaiting approval — resumable, not interrupted.
	created(ids["waiting"])
	appendEvent(ids["waiting"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_5"},
		Payload:     map[string]any{"input": "approve?"},
	})
	appendEvent(ids["waiting"], storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_5"},
		Payload:     map[string]any{"awaiting": string(types.AwaitingApproval)},
	})
	_ = ctx
	return rt, writer, ids
}

// The batch flag has to answer exactly what the per-session recovery read
// answers, or a list row and the session page disagree about the same session.
func TestRecoveryFlagsMatchRecoveryStatusPerSession(t *testing.T) {
	ctx := context.Background()
	rt, _, ids := recoveryFlagsFixture(t)

	sessionIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		sessionIDs = append(sessionIDs, id)
	}
	flags := rt.RecoveryFlags(ctx, sessionIDs)

	want := map[string]struct {
		running     bool
		interrupted bool
		count       int
	}{
		"settled": {false, false, 0},
		"team":    {false, true, 1},
		"legacy":  {false, false, 0},
		"busy":    {true, false, 0},
		"waiting": {false, false, 0},
	}
	for name, id := range ids {
		status, err := rt.RecoveryStatus(ctx, id)
		require.NoError(t, err, name)
		got, ok := flags[id]
		require.True(t, ok, "the batch must answer every requested session (%s)", name)
		require.Equal(t, status.Running, got.Running, name)
		require.Equal(t, len(status.Interrupted) > 0, got.Interrupted, name)
		require.Equal(t, len(status.Interrupted), got.Count, name)
		require.Equal(t, want[name].running, got.Running, name)
		require.Equal(t, want[name].interrupted, got.Interrupted, name)
		require.Equal(t, want[name].count, got.Count, name)
	}
}

// One read of the durable task store serves the whole batch: the per-session
// scan is what the list row was built to avoid.
func TestRecoveryFlagsReadsTheTaskStoreOnce(t *testing.T) {
	ctx := context.Background()
	rt, _, ids := recoveryFlagsFixture(t)
	tasks := &countingTaskStore{memoryTaskStore: memoryTaskStore{tasks: []types.ToolTask{{
		ID: "task-done", FlowSessionID: ids["settled"], ToolName: types.ToolNameTeamRun, Status: types.ToolTaskCompleted,
	}}}}
	rt.SetTaskStore(tasks)

	flags := rt.RecoveryFlags(ctx, []string{ids["settled"], ids["team"], ids["legacy"], ids["waiting"], ids["busy"]})
	require.True(t, flags[ids["team"]].Interrupted)
	require.LessOrEqual(t, tasks.listCalls, 1, "the batch reads the durable task list at most once")
}

type recordingRecoverySource struct {
	asked []string
	flags map[string]types.RecoveryFlag
}

func (s *recordingRecoverySource) RecoveryFlags(ids []string) map[string]types.RecoveryFlag {
	s.asked = append(s.asked, ids...)
	out := make(map[string]types.RecoveryFlag, len(ids))
	for _, id := range ids {
		if flag, ok := s.flags[id]; ok {
			out[id] = flag
		}
	}
	return out
}

// The derived source answers the non-busy sessions; a busy session keeps the
// Running short circuit and never reaches the source, and a session the source
// cannot answer falls back to the live fold with the same result.
func TestRecoveryFlagsUsesDerivedSource(t *testing.T) {
	rt, _, ids := recoveryFlagsFixture(t)
	ctx := context.Background()
	all := []string{ids["settled"], ids["team"], ids["legacy"], ids["busy"], ids["waiting"]}
	baseline := rt.RecoveryFlags(ctx, all)
	require.True(t, baseline[ids["team"]].Interrupted, "the live fold sees the unfinished team turn")

	source := &recordingRecoverySource{flags: map[string]types.RecoveryFlag{
		ids["team"]: {Interrupted: true, Count: 2},
	}}
	rt.SetDerivedRecoverySource(source)
	flags := rt.RecoveryFlags(ctx, all)
	require.Equal(t, types.RecoveryFlag{Interrupted: true, Count: 2}, flags[ids["team"]],
		"the derived source's answer wins over the live fold")
	require.Equal(t, baseline[ids["settled"]], flags[ids["settled"]], "unanswered sessions fall back to the fold")
	require.Equal(t, baseline[ids["waiting"]], flags[ids["waiting"]])
	require.True(t, flags[ids["busy"]].Running)
	require.False(t, flags[ids["busy"]].Interrupted)
	for _, id := range source.asked {
		require.NotEqual(t, ids["busy"], id, "a busy session is short-circuited before the source")
	}
}
