package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A queued message must not be run while the session is parked, even though the
// message is sitting right there.
//
// The guard is the reason drainQueuedInput waits instead of relaxing this: a
// session in waiting_tool has a Tool task still running, and starting a fresh
// turn here would stack a second open turn on top of it — the failure
// checkNewTurnAllowed documents. Tightening the retry must never turn into
// loosening this.
func TestPendingUserInputRefusesWhileParked(t *testing.T) {
	ctx := context.Background()
	fileStore := storage.NewFileStore(t.TempDir())
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, storage.NewJSONLSessionWriter(fileStore), nil)

	for _, status := range []types.SessionStatus{types.SessionRunning, types.SessionWaitingTool, types.SessionWaitingApproval} {
		session := seedMailboxSession(t, runtime, newID("fs"), status)
		_, err := runtime.enqueueMessage(ctx, session, types.FlowTurn{ID: newID("ft")},
			types.MailboxAddress{TeamID: "default"}, mailboxKindUser,
			map[string]any{"input": "hello"})
		require.NoError(t, err)

		require.True(t, runtime.hasPendingUserInput(ctx, session.ID),
			"%s: the message must be visible in the queue", status)
		_, _, ok := runtime.pendingUserInput(ctx, session.ID)
		require.False(t, ok,
			"%s: a parked session must not be handed a queued turn", status)
	}
}

// The idle case is the one the drain exists for: same message, runnable state.
func TestPendingUserInputServesWhenIdle(t *testing.T) {
	ctx := context.Background()
	fileStore := storage.NewFileStore(t.TempDir())
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, storage.NewJSONLSessionWriter(fileStore), nil)

	session := seedMailboxSession(t, runtime, newID("fs"), types.SessionIdle)
	_, err := runtime.enqueueMessage(ctx, session, types.FlowTurn{ID: newID("ft")},
		types.MailboxAddress{TeamID: "default"}, mailboxKindUser,
		map[string]any{"input": "hello"})
	require.NoError(t, err)

	msg, _, ok := runtime.pendingUserInput(ctx, session.ID)
	require.True(t, ok, "an idle session with a queued message must be served")
	require.Equal(t, "hello", msg.Payload["input"])
}

// A turn that ended cancelled or failed leaves the session in a terminal state,
// and nothing moves it back to idle. The queued message must be served from
// there: refusing it means the next message the user sends is accepted into the
// mailbox and then never runs.
func TestPendingUserInputServesAfterTerminalTurn(t *testing.T) {
	ctx := context.Background()
	fileStore := storage.NewFileStore(t.TempDir())
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, storage.NewJSONLSessionWriter(fileStore), nil)

	for _, status := range []types.SessionStatus{
		types.SessionCancelled,
		types.SessionFailed,
		types.SessionCompleted,
		types.SessionInterrupted,
	} {
		session := seedMailboxSession(t, runtime, newID("fs"), status)
		_, err := runtime.enqueueMessage(ctx, session, types.FlowTurn{ID: newID("ft")},
			types.MailboxAddress{TeamID: "default"}, mailboxKindUser,
			map[string]any{"input": "hello"})
		require.NoError(t, err)

		msg, _, ok := runtime.pendingUserInput(ctx, session.ID)
		require.True(t, ok, "%s: a terminal session must still serve its queued turn", status)
		require.Equal(t, "hello", msg.Payload["input"])
	}
}

// Cancelling writes the status before the turn unwinds, so a terminal status
// alone does not prove the session is free. The live turn holds the queue until
// it clears; only then does the stored message start.
func TestPendingUserInputWaitsForLiveTurnToUnwind(t *testing.T) {
	ctx := context.Background()
	fileStore := storage.NewFileStore(t.TempDir())
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, storage.NewJSONLSessionWriter(fileStore), nil)

	session := seedMailboxSession(t, runtime, newID("fs"), types.SessionCancelled)
	_, err := runtime.enqueueMessage(ctx, session, types.FlowTurn{ID: newID("ft")},
		types.MailboxAddress{TeamID: "default"}, mailboxKindUser,
		map[string]any{"input": "hello"})
	require.NoError(t, err)

	_, clear := runtime.markTurnRunning(ctx, session.ID)
	_, _, ok := runtime.pendingUserInput(ctx, session.ID)
	require.False(t, ok, "a live turn must hold the queue even when the status is already terminal")

	clear()
	_, _, ok = runtime.pendingUserInput(ctx, session.ID)
	require.True(t, ok, "the queue resumes once the turn has unwound")
}
