package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// signalingTeamRuntime reports when the callee's round has started so the test
// can observe the slot state while RunTeam is waiting for settlement.
type signalingTeamRuntime struct {
	inputRecordingTeamRuntime
	started chan struct{}
}

func (r *signalingTeamRuntime) Run(ctx context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	close(r.started)
	result, err := r.inputRecordingTeamRuntime.Run(ctx, req)
	// The callee ran a tool, so it is not the "finished without calling any
	// tool" failure that the idle-callee guard rejects.
	result.CallResults = map[string]types.CallResult{
		"work": {Status: types.TurnCompleted, ToolCalls: 1},
	}
	return result, err
}

// A call waiting for its callee to settle must not hold the callee's execution
// slot: settling needs the callee to run another round, and that round checks
// out the same slot. Holding it while waiting deadlocks the call against
// itself until someone cancels the session.
func TestRunTeamReleasesSlotBeforeAwaitingSettlement(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	teamRT := &signalingTeamRuntime{started: make(chan struct{})}
	rt := newTestRuntime(testDefinitions(), teamRT, writer, nil)
	session := seedMailboxSession(t, rt, "fs-settle-slot", types.SessionIdle)

	// A downstream call of the callee is still running, so RunTeam enters the
	// settle wait after the callee's first round.
	store := &memoryTaskStore{tasks: []types.ToolTask{{
		ID:            "t1",
		FlowSessionID: session.ID,
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments:     map[string]any{"caller_team": "verify"},
	}}}
	rt.SetTaskStore(store)

	// The callee's previous word, so the settle wait has a baseline to differ
	// from (a call with no reply yet settles to nothing when its downstream
	// clears before the conclusion lands).
	require.NoError(t, rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: session.ID,
			FlowTurnID:    "ft-before",
			TeamID:        "verify",
		},
		Payload: map[string]any{"reply": "还在核实"},
	}))

	done := make(chan types.TeamCallOutcome, 1)
	errCh := make(chan error, 1)
	go func() {
		outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
			FlowSessionID: session.ID,
			CallerTeam:    "default",
			TeamID:        "verify",
			Item:          "核实主分支",
		})
		errCh <- err
		done <- outcome
	}()

	select {
	case <-teamRT.started:
	case <-time.After(2 * time.Second):
		t.Fatal("callee round never started")
	}

	require.Eventually(t, func() bool {
		return !rt.teamBusy(session.ID, "verify")
	}, time.Second, 10*time.Millisecond,
		"the slot must be free while the call waits for the callee to settle")

	// Let the callee conclude: its downstream task finishes and it replies.
	store.mu.Lock()
	store.tasks[0].Status = types.ToolTaskCompleted
	store.mu.Unlock()
	require.NoError(t, rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: session.ID,
			FlowTurnID:    "ft-settle",
			TeamID:        "verify",
		},
		Payload: map[string]any{"reply": "主分支是 main"},
	}))

	select {
	case outcome := <-done:
		require.NoError(t, <-errCh)
		require.Equal(t, "done", outcome.Status, outcome.Error)
		require.Equal(t, "主分支是 main", outcome.Reply, "the settled conclusion is what the caller gets")
	case <-time.After(3 * time.Second):
		t.Fatal("RunTeam did not return after the callee concluded")
	}
}
