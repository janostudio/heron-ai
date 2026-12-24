package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// recordCapturingTeam keeps the record inputs every dispatched turn received.
type recordCapturingTeam struct {
	mu  sync.Mutex
	got [][]types.SharedRecord
}

func (c *recordCapturingTeam) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	c.mu.Lock()
	c.got = append(c.got, append([]types.SharedRecord(nil), req.Records...))
	c.mu.Unlock()
	req.TeamTurn.StopReason = types.StopEndTurn
	return types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: "worker finished",
		Next:  &types.Route{Action: types.NextProceed},
		CallResults: map[string]types.CallResult{
			"work": {Status: types.TurnCompleted, ToolCalls: 1},
		},
	}, nil
}

func (c *recordCapturingTeam) lastRecords() []types.SharedRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.got) == 0 {
		return nil
	}
	return c.got[len(c.got)-1]
}

func dispatchRecordDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID:          "dispatch-records",
			EntryTeamID: "desk",
			Teams: map[string]types.FlowTeamBinding{
				"desk": {
					ID:          "desk",
					TeamID:      "desk-team",
					CanActivate: []string{"worker"},
					Inputs:      types.InputSpec{UserMessage: true},
				},
				"worker": {
					ID:        "worker",
					TeamID:    "worker-team",
					Lifecycle: types.TeamLifecycleIsolated,
					Inputs: types.InputSpec{
						UserMessage: true,
						FlowRecords: []string{"DeskReply"},
					},
				},
			},
		},
		Teams: map[string]types.Team{
			"desk-team":   {ID: "desk-team", Output: types.OutputSpec{Record: "DeskReply"}},
			"worker-team": {ID: "worker-team"},
		},
	}
}

// A dispatched Team reads the records its binding declares. Sending none made
// every command call that templated ${records.<Name>.Data.<field>} fail before
// an agent ran.
func TestRunTeamDispatchReadsDeclaredRecords(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	rt := newTestRuntime(dispatchRecordDefinitions(), worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))

	session := types.FlowSession{
		ID:        "fs_dispatch_records",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	writeFlowSession(t, rt, session)

	base := time.Now().UTC().Add(-time.Hour)
	for _, record := range []types.SharedRecord{
		{
			RecordID: "desk-reply-old", Name: "DeskReply", Kind: "agent_result",
			Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
			Summary: "previous task", CreatedAt: base,
		},
		{
			RecordID: "desk-reply-task", Name: "DeskReply", Kind: "agent_result",
			Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
			Summary: "this task", CreatedAt: base.Add(30 * time.Minute),
		},
	} {
		require.NoError(t, rt.evidence.Publish(ctx, session.ID, record))
	}

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-1",
		DispatchedAt:  base.Add(10 * time.Minute),
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_dispatch_records:desk", CallID: "call-1"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)

	records := worker.lastRecords()
	require.Len(t, records, 1, "the window opens at dispatch, so the older record is not this task's input")
	require.Equal(t, "desk-reply-task", records[0].RecordID)
}

// Only a command call turns a missing record into a hard failure, so only it
// makes a dispatch wait for the caller's turn to end. An agent call that lists
// the record just reads one input less.
func TestWaitIsScopedToCommandCallsReadingCallerOutput(t *testing.T) {
	defs := dispatchRecordDefinitions()
	worker := defs.Teams["worker-team"]
	worker.Calls = map[string]types.Call{
		"work": {ID: "work", Type: types.CallAgent, Inputs: types.InputSpec{FlowRecords: []string{"DeskReply"}}},
	}
	defs.Teams["worker-team"] = worker
	binding := defs.Flow.Teams["worker"]
	output := callerOutputRecord(defs, "desk")
	require.Equal(t, "DeskReply", output)
	require.False(t, calleeCommandReadsRecord(defs, binding, output))

	worker.Calls["run"] = types.Call{ID: "run", Type: types.CallCommand, Inputs: types.InputSpec{FlowRecords: []string{"DeskReply"}}}
	defs.Teams["worker-team"] = worker
	require.True(t, calleeCommandReadsRecord(defs, binding, output))
}

// A command call that reads the caller's own output record waits until the
// caller publishes it. Without the wait the record does not exist yet and the
// call fails on an empty input set.
func TestRunTeamWaitsForCallerTurnBeforeCommandCall(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	defs := dispatchRecordDefinitions()
	workerTeam := defs.Teams["worker-team"]
	workerTeam.Calls = map[string]types.Call{
		"run": {ID: "run", Type: types.CallCommand, Inputs: types.InputSpec{FlowRecords: []string{"DeskReply"}}},
	}
	defs.Teams["worker-team"] = workerTeam

	rt := newTestRuntime(defs, worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))
	session := types.FlowSession{
		ID:        "fs_dispatch_wait",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-time.Hour),
	}
	writeFlowSession(t, rt, session)

	// The caller ends its turn a moment after dispatching, which is when it
	// publishes the record the callee's command call interpolates.
	go func() {
		time.Sleep(300 * time.Millisecond)
		// The caller publishes its output as pending while the work it handed on
		// is in flight: that line carries the dispatch parameters.
		_ = rt.evidence.Publish(ctx, session.ID, types.SharedRecord{
			RecordID: "desk-reply-turn", Name: "DeskReply", Kind: "agent_result",
			Scope: types.RecordScopeFlow, Status: types.RecordPending, Revision: 1,
			Summary: "this task", CreatedAt: time.Now().UTC(),
		})
	}()

	started := time.Now()
	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-wait",
		DispatchedAt:  started,
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_dispatch_wait:desk", CallID: "call-1"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)
	require.GreaterOrEqual(t, time.Since(started), callerTurnPollInterval,
		"the dispatch must wait for the caller's turn rather than run against an empty input set")

	records := worker.lastRecords()
	require.Len(t, records, 1)
	require.Equal(t, "desk-reply-turn", records[0].RecordID)
}

// A caller turn that ended without publishing its output record will never
// publish one. Waiting the full window only delays the failure and leaves the
// queued task exposed to the next restart.
func TestRunTeamDoesNotWaitForATurnThatAlreadyEnded(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	defs := dispatchRecordDefinitions()
	workerTeam := defs.Teams["worker-team"]
	workerTeam.Calls = map[string]types.Call{
		"run": {ID: "run", Type: types.CallCommand, Inputs: types.InputSpec{FlowRecords: []string{"DeskReply"}}},
	}
	defs.Teams["worker-team"] = workerTeam

	rt := newTestRuntime(defs, worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))
	session := types.FlowSession{
		ID:        "fs_dispatch_ended",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-time.Hour),
	}
	writeFlowSession(t, rt, session)
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: session.ID,
			TeamTurnID:    "tt_caller",
		},
		Payload: map[string]any{},
	}))

	started := time.Now()
	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-ended",
		AgentTurnID:   "tt_caller:dev-lead",
		DispatchedAt:  started,
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_dispatch_ended:desk", CallID: "call-1"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)
	require.Less(t, time.Since(started), callerTurnPollInterval,
		"a turn that already ended must not be waited on")
	require.Empty(t, worker.lastRecords())
}

// The message a caller sees when the callee never got as far as an agent has to
// name the call that broke. Without it the caller was told the Team "finished
// without calling any tool" and went looking for an agent that never started.
func TestFirstCallFailureNamesTheBrokenCall(t *testing.T) {
	detail := firstCallFailure(map[string]types.CallResult{
		"slot":          {Error: "env AUTO_TASK: record \"OwnerReply\" not found among call inputs"},
		"similar_fixes": {Error: "exit status 2"},
	})
	require.Equal(t, `call "similar_fixes": exit status 2`, detail)

	require.Empty(t, firstCallFailure(map[string]types.CallResult{
		"fix": {ToolCalls: 2},
	}))
}

func TestNextCallerTurnPollIntervalBacksOffAndCaps(t *testing.T) {
	require.Equal(t, 2*callerTurnPollInterval, nextCallerTurnPollInterval(callerTurnPollInterval))
	require.Equal(t, callerTurnPollMaxInterval, nextCallerTurnPollInterval(callerTurnPollMaxInterval))
	require.Equal(t, callerTurnPollMaxInterval, nextCallerTurnPollInterval(callerTurnPollMaxInterval-1))
}

// A dispatch inherits the caller turn's record window: a record produced by an
// upstream Team earlier in the same task predates this dispatch and still has
// to be readable by the callee's command calls.
func TestRunTeamRecordSinceKeepsUpstreamRecordsOfSameTask(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	rt := newTestRuntime(dispatchRecordDefinitions(), worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))

	session := types.FlowSession{
		ID:        "fs_dispatch_record_since",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	writeFlowSession(t, rt, session)

	base := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, rt.evidence.Publish(ctx, session.ID, types.SharedRecord{
		RecordID: "desk-reply-upstream", Name: "DeskReply", Kind: "agent_result",
		Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
		Summary: "upstream result", CreatedAt: base,
	}))

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-upstream",
		DispatchedAt:  base.Add(10 * time.Minute),
		RecordSince:   base.Add(-time.Minute),
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_dispatch_record_since:desk", CallID: "call-1"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)

	records := worker.lastRecords()
	require.Len(t, records, 1)
	require.Equal(t, "desk-reply-upstream", records[0].RecordID)
}

// A blocked task continued by a new user message opens a new turn window, but
// the upstream records of the same task_key were produced before it. They stay
// readable; a record from another task stays bounded by the window.
func TestRunTeamSameTaskKeyRecordsSurviveANewTurnWindow(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	rt := newTestRuntime(dispatchRecordDefinitions(), worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))

	session := types.FlowSession{
		ID:        "fs_dispatch_same_task",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	writeFlowSession(t, rt, session)

	for _, teamSession := range []types.TeamSession{
		{
			ID: "fs_dispatch_same_task:coding:1", FlowSessionID: session.ID, TeamID: "coding",
			Lifecycle: types.TeamLifecycleIsolated, TaskKey: "repo-a-143",
		},
		{
			ID: "fs_dispatch_same_task:coding:2", FlowSessionID: session.ID, TeamID: "coding",
			Lifecycle: types.TeamLifecycleIsolated, TaskKey: "other-task",
		},
	} {
		require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventTeamSessionCreated, FlowSessionID: session.ID},
			Payload:     map[string]any{"team_session": teamSession},
		}))
	}

	base := time.Now().UTC().Add(-time.Hour)
	for _, record := range []types.SharedRecord{
		{
			RecordID: "same-task", Name: "DeskReply", Scope: types.RecordScopeFlow,
			Status: types.RecordActive, Revision: 1, Summary: "upstream", CreatedAt: base,
			Producer: types.ProducerRef{
				TeamSessionID: "fs_dispatch_same_task:coding:1",
				TaskContextID: "fs_dispatch_same_task:coding:1",
			},
		},
		{
			RecordID: "other-task", Name: "DeskReply", Scope: types.RecordScopeFlow,
			Status: types.RecordActive, Revision: 1, Summary: "other", CreatedAt: base,
			Producer: types.ProducerRef{
				TeamSessionID: "fs_dispatch_same_task:coding:2",
				TaskContextID: "fs_dispatch_same_task:coding:2",
			},
		},
	} {
		require.NoError(t, rt.evidence.Publish(ctx, session.ID, record))
	}

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "repo-a-143",
		DispatchedAt:  base.Add(20 * time.Minute),
		RecordSince:   base.Add(15 * time.Minute),
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_dispatch_same_task:desk", CallID: "call-1"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)

	records := worker.lastRecords()
	require.Len(t, records, 1)
	require.Equal(t, "same-task", records[0].RecordID, "the same-task record survives the new turn window")
}

// A dispatcher may carry a Flow record it can read or produces; the callee
// reads it even when its binding inputs declare nothing.
func TestRunTeamCarriesCallerVisibleRecord(t *testing.T) {
	ctx := context.Background()
	defs := dispatchRecordDefinitions()
	workerBinding := defs.Flow.Teams["worker"]
	workerBinding.Inputs = types.InputSpec{UserMessage: true}
	defs.Flow.Teams["worker"] = workerBinding

	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	rt := newTestRuntime(defs, worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))

	session := types.FlowSession{
		ID:        "fs_carried_record",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	writeFlowSession(t, rt, session)
	record := types.SharedRecord{
		RecordID: "desk-reply-carried", Name: "DeskReply", Kind: "agent_result",
		Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
		Summary: "carried conclusion", CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	require.NoError(t, rt.evidence.Publish(ctx, session.ID, record))

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-1",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_carried_record:desk", CallID: "call-1"},
		Records:       []string{"DeskReply"},
	})
	require.NoError(t, err)
	require.Empty(t, outcome.Error)
	require.Equal(t, []types.SharedRecord{record}, worker.lastRecords())
}

// A record the caller can neither read nor produce cannot be carried, and the
// dispatch fails before the callee runs.
func TestRunTeamRejectsRecordOutsideCallerVisibility(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	worker := &recordCapturingTeam{}
	rt := newTestRuntime(dispatchRecordDefinitions(), worker,
		storage.NewJSONLSessionWriter(files), storage.NewJSONLEvidenceStore(files))

	session := types.FlowSession{
		ID:        "fs_hidden_record",
		FlowID:    "dispatch-records",
		Status:    types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	writeFlowSession(t, rt, session)
	require.NoError(t, rt.evidence.Publish(ctx, session.ID, types.SharedRecord{
		RecordID: "hidden-1", Name: "HiddenReport", Kind: "agent_result",
		Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
		Summary: "not this caller's to pass", CreatedAt: time.Now().UTC().Add(-time.Minute),
	}))

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "desk",
		TeamID:        "worker",
		TaskKey:       "task-1",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs_hidden_record:desk", CallID: "call-1"},
		Records:       []string{"HiddenReport"},
	})
	require.NoError(t, err)
	require.Contains(t, outcome.Error, "cannot be carried")
	require.Empty(t, worker.lastRecords())
}
