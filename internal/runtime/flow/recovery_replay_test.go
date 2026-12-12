package flow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// seedInterruptedTeamTurn writes the smallest event stream that shows a Team
// turn which started and never finished, which is what a killed process leaves
// behind.
func seedInterruptedTeamTurn(t *testing.T, writer storage.SessionWriter, sessionID, teamID, teamTurnID string) {
	t.Helper()
	seedInterruptedTeamTurnAs(t, writer, sessionID, teamID, teamTurnID, types.SessionRunning)
}

// seedInterruptedTeamTurnAs is the same stream with a chosen session status,
// which is how a caller reaches an entry point that first checks the status.
func seedInterruptedTeamTurnAs(
	t *testing.T, writer storage.SessionWriter, sessionID, teamID, teamTurnID string, status types.SessionStatus,
) {
	t.Helper()
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(writer, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{
			ID: sessionID, FlowID: "code-fix", Status: status, CreatedAt: now, UpdatedAt: now,
		}},
	}))
	require.NoError(t, appendTestEvent(writer, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft_1",
		},
		Payload: map[string]any{"input": "go"},
	}))
	require.NoError(t, appendTestEvent(writer, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft_1",
			TeamID:        teamID,
			TeamTurnID:    teamTurnID,
		},
		Payload: map[string]any{"input": "go"},
	}))
}

func commandTeam(id, callID, replayPolicy string) types.Team {
	return types.Team{
		ID: id,
		Calls: map[string]types.Call{
			callID: {
				ID:      callID,
				Type:    types.CallCommand,
				Command: &types.CommandSpec{Command: "prepare", ReplayPolicy: replayPolicy},
			},
		},
	}
}

// A retry restarts the Team turn from its first call, so a command that did not
// opt into replay makes the retry impossible. The status has to withdraw
// safe_to_retry before the button is pressed, and name the call.
func TestRecoveryStatusWithdrawsRetryForCommandWithoutReplayPolicy(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = commandTeam("verify", "prep", "")

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_replay_blocked"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	status, err := runtime.RecoveryStatus(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.False(t, status.Interrupted[0].SafeToRetry, "an unreplayable command must not be offered as retryable")
	require.Contains(t, status.Interrupted[0].RetryReason, "prep")
	require.Contains(t, status.Interrupted[0].RetryReason, "replay_policy")
}

// The counterpart: a Team whose only command opted into replay keeps the retry.
func TestRecoveryStatusKeepsRetryForReplayableCommand(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = commandTeam("verify", "prep", types.ReplayAllow)

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_replay_allowed"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	status, err := runtime.RecoveryStatus(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.True(t, status.Interrupted[0].SafeToRetry)
}

// Refused synchronously: on the retry path the turn runs on the lifecycle
// context and its failure is only logged, so a definition that forbids replay
// would leave the caller with an accepted request that does nothing.
func TestRecoverRetryWithUnreplayableCommandIsRefused(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = commandTeam("verify", "prep", "")

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_replay_refused"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	_, err := runtime.Recover(context.Background(), sessionID, types.RecoveryRequest{
		Action:                types.RecoveryRetry,
		TargetTurnID:          "tt_1",
		AllowSideEffectReplay: true,
	})
	require.Error(t, err)
	require.True(t, errors.Is(err, types.ErrReplayBlocked), "want ErrReplayBlocked, got %v", err)
	require.Contains(t, err.Error(), "prep")
}

// New input is refused because the session is in a state, not because the
// request was malformed; the caller needs the sentinel to answer 409.
func TestHandleInputRefusalCarriesUnfinishedExecution(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = commandTeam("verify", "prep", "")

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_unfinished"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	_, err := runtime.HandleInput(context.Background(), sessionID, "next")
	require.Error(t, err)
	require.True(t, errors.Is(err, types.ErrUnfinishedExecution), "want ErrUnfinishedExecution, got %v", err)
}

// Resume is the other entry point that refuses for the same reason, and it
// reaches the check through a different branch.
func TestResumeRefusalCarriesUnfinishedExecution(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = commandTeam("verify", "prep", "")

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_unfinished_resume"
	seedInterruptedTeamTurnAs(t, writer, sessionID, "verify", "tt_1", types.SessionIdle)

	_, err := runtime.Resume(context.Background(), sessionID, "next")
	require.Error(t, err)
	require.True(t, errors.Is(err, types.ErrUnfinishedExecution), "want ErrUnfinishedExecution, got %v", err)
}

// Webhooks are refused for the same reason and must report the same way.
func TestRecoveryStatusWithdrawsRetryForWebhookWithoutReplayPolicy(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = types.Team{
		ID: "verify",
		Calls: map[string]types.Call{
			"notify": {
				ID:      "notify",
				Type:    types.CallWebhook,
				Webhook: &types.WebhookSpec{URL: "https://example.com/hook"},
			},
		},
	}

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_webhook_blocked"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	status, err := runtime.RecoveryStatus(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.False(t, status.Interrupted[0].SafeToRetry)
	require.Contains(t, status.Interrupted[0].RetryReason, "notify")
}

// idempotent without a key is refused by the executor, so it cannot count as
// replayable here either.
func TestRecoveryStatusWithdrawsRetryForIdempotentCommandWithoutKey(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify"] = types.Team{
		ID: "verify",
		Calls: map[string]types.Call{
			"prep": {
				ID:   "prep",
				Type: types.CallCommand,
				Command: &types.CommandSpec{
					Command:      "prepare",
					ReplayPolicy: types.ReplayIdempotent,
				},
			},
		},
	}

	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)

	sessionID := "fs_idempotent_blocked"
	seedInterruptedTeamTurn(t, writer, sessionID, "verify", "tt_1")

	status, err := runtime.RecoveryStatus(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.False(t, status.Interrupted[0].SafeToRetry)
	require.Contains(t, status.Interrupted[0].RetryReason, "idempotency_key")
}
