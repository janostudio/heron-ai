package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func seedDanglingCallEvents(t *testing.T, rt *Runtime, sessionID, flowTurnID, teamTurnID, callTurnID string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    flowTurnID,
		},
		Payload: map[string]any{"input": "old work"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    flowTurnID,
			TeamSessionID: sessionID + ":verify:1",
			TeamTurnID:    teamTurnID,
			TeamID:        "verify",
		},
		Payload: map[string]any{"input": "old work"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    flowTurnID,
			TeamSessionID: sessionID + ":verify:1",
			TeamTurnID:    teamTurnID,
			TeamID:        "verify",
			CallID:        "work",
			CallTurnID:    callTurnID,
			CallType:      types.CallAgent,
		},
		Payload: map[string]any{"input": "old work"},
	}))
}

func TestInterruptedExecutionsSkipsStartsBeforeAbandonMarker(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Seq: 1, Type: types.EventTeamTurnStarted,
				FlowSessionID: "fs-abandon-events", FlowTurnID: "ft-1",
				TeamTurnID: "tt-1", TeamID: "work",
			},
			Payload: map[string]any{"input": "before"},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 2, Type: types.EventRecoveryAbandoned,
				FlowSessionID: "fs-abandon-events",
			},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 3, Type: types.EventTeamTurnStarted,
				FlowSessionID: "fs-abandon-events", FlowTurnID: "ft-2",
				TeamTurnID: "tt-2", TeamID: "work",
			},
			Payload: map[string]any{"input": "after"},
		},
	}

	got := interruptedExecutions(events, liveIndex{})
	require.Len(t, got, 1)
	require.Equal(t, "tt-2", got[0].TeamTurnID)
}

func TestCancelAbandonsInterruptedExecutions(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, storage.NewJSONLEvidenceStore(files))
	session := seedMailboxSession(t, rt, "fs-abandon-cancel", types.SessionRunning)
	seedDanglingCallEvents(t, rt, session.ID, "ft-old", "tt-old", "tt-old:work")

	status, err := rt.RecoveryStatus(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)

	require.NoError(t, rt.Cancel(ctx, session.ID))

	status, err = rt.RecoveryStatus(ctx, session.ID)
	require.NoError(t, err)
	require.Empty(t, status.Interrupted, "cancel abandons the executions left unfinished before it")
	require.NotEmpty(t, status.RecoveryHistory)
	require.Equal(t, "abandoned", status.RecoveryHistory[len(status.RecoveryHistory)-1].Status)

	reloaded, err := rt.loadSession(ctx, session.ID)
	require.NoError(t, err)
	require.NoError(t, rt.checkNewTurnAllowed(ctx, reloaded, "default"),
		"the next message must not be refused after the interrupted work was abandoned")
}

func TestSubmitInputRefusedWritesNoRoutedEvent(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, storage.NewJSONLEvidenceStore(files))
	session := seedMailboxSession(t, rt, "fs-refused-route", types.SessionRunning)
	seedDanglingCallEvents(t, rt, session.ID, "ft-old", "tt-old", "tt-old:work")

	_, err := rt.SubmitInput(ctx, session.ID, "refused", nil)
	require.ErrorContains(t, err, "unfinished execution")

	replay, err := writer.Replay(ctx, session.ID)
	require.NoError(t, err)
	for _, event := range replay.Events {
		require.NotEqual(t, types.EventUserInputRouted, event.Type,
			"a refused message must not leave a routing event behind")
	}
}
