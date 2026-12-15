package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A busy Team is a queue, not an error: a dispatch waits for the slot without a
// deadline and acquires it as soon as the round in front finishes.
func TestAcquireTeamSlotWaitsUntilReleased(t *testing.T) {
	rt := &Runtime{}
	require.True(t, rt.tryMarkTeamBusySeq("fs-q", "work", 0), "another round holds the slot")

	go func() {
		time.Sleep(300 * time.Millisecond)
		rt.clearTeamBusySeq("fs-q", "work", 0)
	}()

	start := time.Now()
	require.NoError(t, rt.acquireTeamSlot(context.Background(), "fs-q", "work", 0))
	require.GreaterOrEqual(t, time.Since(start), 250*time.Millisecond,
		"acquire must wait for the holder instead of giving up")
}

// Cancellation is the only thing that ends the slot wait early.
func TestAcquireTeamSlotEndsOnCancel(t *testing.T) {
	rt := &Runtime{}
	require.True(t, rt.tryMarkTeamBusySeq("fs-q2", "work", 0))

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := rt.acquireTeamSlot(ctx, "fs-q2", "work", 0)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A session still running another turn is busy, not stuck: the wake-up waits
// for idle without a deadline and resumes once the turn finishes.
func TestWaitForIdleWaitsForRunningSession(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-busy", types.SessionRunning)

	go func() {
		time.Sleep(300 * time.Millisecond)
		idle := session
		idle.Status = types.SessionIdle
		_ = rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowSessionUpdated, FlowSessionID: session.ID},
			Payload:     map[string]any{"session": idle},
		})
	}()

	start := time.Now()
	require.NoError(t, rt.waitForIdle(context.Background(), session.ID))
	require.GreaterOrEqual(t, time.Since(start), 250*time.Millisecond,
		"waitForIdle must wait for the running session, not give up")
}

// A terminal session never becomes idle again: the wait has to fail instead of
// polling until ctx is cancelled (the completion callback passes a context that
// is never cancelled).
func TestWaitForIdleFailsOnTerminalSession(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-terminal", types.SessionCancelled)

	done := make(chan error, 1)
	go func() { done <- rt.waitForIdle(context.Background(), session.ID) }()

	select {
	case err := <-done:
		require.Error(t, err, "a cancelled session cannot accept a turn")
	case <-time.After(2 * time.Second):
		t.Fatal("waitForIdle kept polling a terminal session")
	}
}

// A conclusion that repeats the callee's earlier words is still a new
// conclusion: the settle check reads the event sequence, not only the text.
func TestAwaitTeamSettlementAcceptsRepeatedConclusionText(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	store := &memoryTaskStore{tasks: []types.ToolTask{{
		ID:            "t1",
		FlowSessionID: "fs-same",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments:     map[string]any{"caller_team": "owner"},
	}}}
	rt.SetTaskStore(store)
	session := seedMailboxSession(t, rt, "fs-same", types.SessionIdle)
	ctx := context.Background()

	// 被调用方先说了一遍，这就是等待基线。
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: session.ID,
			FlowTurnID:    "ft-a",
			TeamID:        "owner",
		},
		Payload: map[string]any{"reply": "结论：可以"},
	}))

	go func() {
		time.Sleep(200 * time.Millisecond)
		store.mu.Lock()
		store.tasks[0].Status = types.ToolTaskCompleted
		store.mu.Unlock()
		time.Sleep(300 * time.Millisecond)
		_ = rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowTurnEnded,
				FlowSessionID: session.ID,
				FlowTurnID:    "ft-b",
				TeamID:        "owner",
			},
			Payload: map[string]any{"reply": "结论：可以"},
		})
	}()

	outcome := rt.awaitTeamSettlement(ctx, session.ID, "owner")
	require.NotNil(t, outcome)
	require.Equal(t, "结论：可以", outcome.Reply)
}

// The only way a settle wait ends without a conclusion is cancellation: there
// is no deadline that would hand back the callee's receipt as an answer.
func TestAwaitTeamSettlementEndsOnCancel(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	store := &memoryTaskStore{tasks: []types.ToolTask{{
		ID:            "t1",
		FlowSessionID: "fs-cancel",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments:     map[string]any{"caller_team": "owner"},
	}}}
	rt.SetTaskStore(store)
	session := seedMailboxSession(t, rt, "fs-cancel", types.SessionIdle)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	outcome := rt.awaitTeamSettlement(ctx, session.ID, "owner")
	require.Nil(t, outcome, "cancelled wait reports no conclusion")
}
