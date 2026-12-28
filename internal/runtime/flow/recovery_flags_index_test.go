package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The derived session_state.interrupted must answer the same question the
// batch RecoveryFlags answers: both run one fold over the same timeline, so the
// five fixture shapes (settled, team-layer leftover, legacy, busy, waiting)
// have to agree one by one.
func TestSessionStateInterruptedMatchesRecoveryFlags(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)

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
			Type: types.EventTeamTurnStarted, FlowTurnID: "ft_2",
			TeamSessionID: ids["team"] + ":worker:1", TeamTurnID: "tt_2", TeamID: "worker",
		},
		Payload: map[string]any{"input": "dispatch"},
	})

	// 3. legacy: only the session record, no recovery events.
	created(ids["legacy"])

	// 4. busy: an executing Team round for this process (SessionBusy short circuit).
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

	_, err := sessionlist.ReindexSessions(files, sessionlist.SessionsDir)
	require.NoError(t, err)

	all := make([]string, 0, len(ids))
	for _, id := range ids {
		all = append(all, id)
	}
	// An orphaned case: a session with no flow started event, only an
	// unfinished Team turn in the team layer (an execution left behind without
	// a flow turn). Both reads must agree that it is interrupted.
	created("fs-rf-orphan")
	_, err = writer.Append(ctx, "fs-rf-orphan", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowSessionID: "fs-rf-orphan",
			TeamSessionID: "fs-rf-orphan:worker:1", TeamTurnID: "tt_orphan", TeamID: "worker",
		},
		Payload: map[string]any{"input": "orphan"},
	})
	require.NoError(t, err)
	ids["orphan"] = "fs-rf-orphan"
	_, err = sessionlist.ReindexSessions(files, sessionlist.SessionsDir)
	require.NoError(t, err)
	all = append(all, ids["orphan"])

	flags := rt.RecoveryFlags(ctx, all)
	for name, id := range ids {
		state, ok := sessionlist.SessionStateFor(files, id)
		require.True(t, ok, "the derived index is ready for %s", name)
		if name == "orphan" {
			require.True(t, flags[id].Interrupted, "an unfinished team turn with no flow started is interrupted")
			require.True(t, state.Interrupted, "the derived index agrees on the orphaned case")
			continue
		}
		if name == "busy" {
			// Busy sessions are Running, not interrupted: the index describes
			// what is on disk and does not see this process's live turn.
			require.True(t, flags[id].Running, name)
			require.False(t, flags[id].Interrupted, name)
			continue
		}
		require.Equal(t, flags[id].Interrupted, state.Interrupted,
			"%s: session_state.interrupted must match RecoveryFlags", name)
	}
}
