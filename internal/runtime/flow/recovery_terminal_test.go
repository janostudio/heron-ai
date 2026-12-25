package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const incompatibleCheckpointMessage = `call "analyze": checkpoint "tt-1:analyze" was recorded under a different AgentConfig: the definition changed after this turn started, which an engine upgrade does. This turn cannot be resumed; start a new one`

func TestTerminalRecoveryErrorMatchesIncompatibleCheckpoint(t *testing.T) {
	require.True(t, terminalRecoveryError(incompatibleCheckpointMessage))
	require.False(t, terminalRecoveryError("call \"analyze\": llm chat: context deadline exceeded"))
	require.False(t, terminalRecoveryError("recovery turn produced no team result"))
}

func TestInterruptedExecutionsIgnoresTargetClosedByRecoveryFailed(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Seq: 1, Type: types.EventFlowTurnStarted,
				FlowSessionID: "fs-terminal-events", FlowTurnID: "ft-1",
			},
			Payload: map[string]any{"input": "work"},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 2, Type: types.EventTeamTurnStarted,
				FlowSessionID: "fs-terminal-events", FlowTurnID: "ft-1",
				TeamSessionID: "fs-terminal-events:work:1", TeamTurnID: "tt-1", TeamID: "work",
			},
			Payload: map[string]any{"input": "work"},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 3, Type: types.EventAgentTurnStarted,
				FlowSessionID: "fs-terminal-events", FlowTurnID: "ft-1",
				TeamSessionID: "fs-terminal-events:work:1", TeamTurnID: "tt-1", TeamID: "work",
				CallID: "work", CallTurnID: "tt-1:work", CallType: types.CallAgent,
			},
			Payload: map[string]any{"input": "work"},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 4, Type: types.EventRecoveryFailed,
				FlowSessionID: "fs-terminal-events", FlowTurnID: "ft-1",
				TeamTurnID: "tt-1", CallTurnID: "tt-1:work", RecoveryOf: "tt-1:work",
			},
			Payload: map[string]any{"error": incompatibleCheckpointMessage},
		},
	}
	require.Empty(t, interruptedExecutions(events, liveIndex{}))
}

func TestRecoveryHistoryReportsFailedStatus(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Seq: 1, Type: types.EventRecoveryRequested, FlowSessionID: "fs-terminal-history",
			},
			Payload: map[string]any{"request": map[string]any{"action": "retry", "target_turn_id": "tt-1:work"}},
		},
		{
			EventHeader: types.EventHeader{
				Seq: 2, Type: types.EventRecoveryFailed, FlowSessionID: "fs-terminal-history",
				CallTurnID: "tt-1:work",
			},
			Payload: map[string]any{"request": map[string]any{"action": "retry", "target_turn_id": "tt-1:work"}},
		},
	}
	history := recoveryHistory(events)
	require.Len(t, history, 2)
	require.Equal(t, "requested", history[0].Status)
	require.Equal(t, "failed", history[1].Status)
	require.Equal(t, types.RecoveryRetry, history[1].Action)
}

func TestCloseTerminalRecoveryStopsRetryingIncompatibleCheckpoint(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-terminal-session"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning, CreatedAt: now, UpdatedAt: now}},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft-terminal"},
		Payload:     map[string]any{"input": "fix it"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft-terminal",
			TeamSessionID: sessionID + ":verify:1", TeamID: "verify", TeamTurnID: "tt-terminal",
		},
		Payload: map[string]any{"input": "fix it"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventAgentTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft-terminal",
			TeamSessionID: sessionID + ":verify:1", TeamID: "verify", TeamTurnID: "tt-terminal",
			CallID: "analyze", CallTurnID: "tt-terminal:analyze", CallType: types.CallAgent,
		},
		Payload: map[string]any{"input": "fix it"},
	}))

	ctx := context.Background()
	status, err := runtime.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	target := status.Interrupted[0]
	request := types.RecoveryRequest{Action: types.RecoveryRetry, TargetTurnID: target.CallTurnID, AllowSideEffectReplay: true}

	// A transient failure must leave the target retryable.
	runtime.closeTerminalRecovery(ctx, sessionID, target, request, "llm chat: context deadline exceeded")
	status, err = runtime.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)

	// A checkpoint written under a definition that no longer exists closes it.
	runtime.closeTerminalRecovery(ctx, sessionID, target, request, incompatibleCheckpointMessage)
	status, err = runtime.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.Empty(t, status.Interrupted)
	require.NotEmpty(t, status.RecoveryHistory)
	require.Equal(t, "failed", status.RecoveryHistory[len(status.RecoveryHistory)-1].Status)
}
