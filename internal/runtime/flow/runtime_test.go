package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// fakeTeamRuntime drives the activation flow: the coordinator activates
// "verify" once, "verify" returns to its caller, and the coordinator then
// ends the turn with a plain proceed. A finished turn must leave the session
// in waiting_input so the same FlowSession stays continuable.
type fakeTeamRuntime struct {
	mu        sync.Mutex
	activated bool
	// devSessions records the TeamSession each "dev" turn saw, in order. It is
	// how the isolated tests pin instance reuse without asserting on events.
	devSessions []types.TeamSession
	// allSessions records every turn's TeamSession, whatever the Team.
	allSessions []types.TeamSession
}

func (f *fakeTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	// A Team runtime always reports how its turn ended; the default fake turn
	// therefore ends normally unless a branch says otherwise.
	req.TeamTurn.StopReason = types.StopEndTurn
	f.mu.Lock()
	f.allSessions = append(f.allSessions, req.TeamSession)
	f.mu.Unlock()
	switch req.TeamTurn.TeamID {
	case "dev":
		f.mu.Lock()
		f.devSessions = append(f.devSessions, req.TeamSession)
		f.mu.Unlock()
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "dev finished",
			Next:  &types.Route{Action: types.NextProceed},
		}, nil
	case "default":
		f.mu.Lock()
		activated := f.activated
		f.activated = true
		f.mu.Unlock()
		if activated {
			return types.TeamTurnResult{
				Turn:  req.TeamTurn,
				Reply: "coordination finished",
				Next:  &types.Route{Action: types.NextProceed},
			}, nil
		}
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "starting diagnosis",
			Next: &types.Route{
				Action: types.NextActivate,
				Teams:  []string{"verify"},
			},
		}, nil
	case "verify":
		record := types.SharedRecord{
			RecordID: "verification-1",
			Kind:     "verification",
			Name:     "VerificationReport",
			Scope:    types.RecordScopeFlow,
			Summary:  "verification passed",
			Status:   types.RecordActive,
			Revision: 1,
		}
		return types.TeamTurnResult{
			Turn:    req.TeamTurn,
			Reply:   "verification passed",
			Records: []types.SharedRecord{record},
			Next:    &types.Route{Action: types.NextReturn},
		}, nil
	default:
		return types.TeamTurnResult{
			Turn: req.TeamTurn,
			Next: &types.Route{Action: types.NextFail, Reason: "unexpected team"},
		}, nil
	}
}

func testDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID:          "code-fix",
			EntryTeamID: "default",
			Teams: map[string]types.FlowTeamBinding{
				"default": {
					ID:          "default",
					TeamID:      "default-team",
					CanActivate: []string{"verify"},
					Inputs: types.InputSpec{
						UserMessage: true,
					},
				},
				"verify": {
					ID:        "verify",
					TeamID:    "verify-team",
					DependsOn: []string{"default"},
				},
			},
		},
		Teams: map[string]types.Team{
			"default-team": {ID: "default-team"},
			"verify-team":  {ID: "verify-team"},
		},
	}
}

func TestRuntimeStartsActivatesAndEndsResumable(t *testing.T) {
	t.Skip("routing dispatch retired: rebuild this flow through the Team tool")
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	evidenceStore := storage.NewJSONLEvidenceStore(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, evidenceStore)

	result, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "code-fix",
		Input:  "verify the change",
	})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.Equal(t, types.AwaitingUser, result.Turn.Awaiting)
	require.Contains(t, result.Reply, "verification passed")
	// Reply concatenates every hop; FinalReply is the hop that ended the turn
	// (default taking the result back with nobody left to route to). A caller
	// relaying Reply would show the intermediate hops' raw output first.
	require.Contains(t, result.Reply, "starting diagnosis")
	require.Equal(t, "coordination finished", result.FinalReply)
	require.Len(t, result.TeamResults, 3)
	require.Len(t, result.Records, 1)

	status, err := runtime.Status(context.Background(), result.Session.ID)
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, status.Status)

	replay, err := sessionWriter.Replay(context.Background(), result.Session.ID)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(replay.Events), 5)

	// The terminal event hoists the reply for callers that relay it without
	// decoding the turn record; that reply must be the answer, not every hop.
	foundTerminal := false
	for _, event := range replay.Events {
		if event.Type != types.EventFlowTurnEnded {
			continue
		}
		foundTerminal = true
		require.Equal(t, "coordination finished", event.Payload["reply"],
			"the hoisted reply must be the terminating hop, not the concatenation")
	}
	require.True(t, foundTerminal, "a waiting_input event must be recorded for the terminal hop")

	records, err := evidenceStore.List(context.Background(), result.Session.ID, types.RecordScopeFlow)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "VerificationReport", records[0].Name)
}

// TestRuntimeSessionStaysResumableAcrossTurns is the regression test for the
// incident where on_proceed action=complete sealed a FlowSession after a
// normal turn and clients were rejected when continuing with session_id.
// Under the new contract a normally finished turn always leaves the session
// continuable, no matter what the Flow configuration says.
func TestRuntimeSessionStaysResumableAcrossTurns(t *testing.T) {
	t.Skip("routing dispatch retired: rebuild this flow through the Team tool")
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "code-fix",
		Input:  "verify the change",
	})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, first.Session.Status)

	second, err := runtime.HandleInput(context.Background(), first.Session.ID, "one more thing")
	require.NoError(t, err)
	require.Equal(t, first.Session.ID, second.Session.ID)
	require.Equal(t, types.SessionIdle, second.Session.Status)

	third, err := runtime.Resume(context.Background(), first.Session.ID, "continue")
	require.NoError(t, err)
	require.Equal(t, first.Session.ID, third.Session.ID)
	require.Equal(t, types.SessionIdle, third.Session.Status)
}

func TestRuntimeResumeRejectsCancelledSession(t *testing.T) {
	t.Skip("routing dispatch retired: rebuild this flow through the Team tool")
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	result, err := runtime.Start(context.Background(), types.StartFlowRequest{FlowID: "code-fix"})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.NoError(t, runtime.Cancel(context.Background(), result.Session.ID))
	_, err = runtime.Resume(context.Background(), result.Session.ID, "continue")
	require.ErrorContains(t, err, "not waiting for input")
}

// waitingInputTeamRuntime simulates a non-coordinator Team pausing
// mid-execution for user input (the AskUserQuestion Tool path): the
// CallResult carries TurnWaitingInput status and no wait route action. The
// FlowRuntime must suspend the session on the Turn status alone instead of
// routing the paused Team onward to the coordinator.
type waitingInputTeamRuntime struct{}

func (waitingInputTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	if req.TeamTurn.TeamID != "verify" {
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "starting diagnosis",
			Next: &types.Route{
				Action: types.NextActivate,
				Teams:  []string{"verify"},
			},
		}, nil
	}
	return types.TeamTurnResult{
		Turn: types.TeamTurn{
			ID:         req.TeamTurn.ID,
			TeamID:     req.TeamTurn.TeamID,
			StopReason: types.StopEndTurn,
			Awaiting:   types.AwaitingUser,
		},
		Next: &types.Route{Action: types.NextProceed},
		CallResults: map[string]types.CallResult{
			"assistant": {
				Status:       types.TurnWaitingInput,
				CallTurnID:   "tt:assistant",
				AgentID:      "assistant",
				CheckpointID: "checkpoint-input",
				Reply:        `{"question":"Continue?"}`,
			},
		},
		Reply: `{"question":"Continue?"}`,
	}, nil
}

func TestRuntimeTeamWaitingInputStatusSuspendsSession(t *testing.T) {
	t.Skip("routing dispatch retired: rebuild this flow through the Team tool")
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), waitingInputTeamRuntime{}, sessionWriter, nil)

	result, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "code-fix", Input: "needs a question answered",
	})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.Len(t, result.TeamResults, 2)
	require.Equal(t, "verify", result.TeamResults[1].Turn.TeamID)
	require.Equal(t, types.AwaitingUser, result.TeamResults[1].Turn.Awaiting)
}

type aggregateResumeTeamRuntime struct {
	mu      sync.Mutex
	runs    int
	resumes int
	lastReq types.TeamTurnRequest
}

func (r *aggregateResumeTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.mu.Lock()
	r.runs++
	r.lastReq = req
	if len(req.ResumeCalls) > 0 {
		r.resumes++
	}
	r.mu.Unlock()

	if len(req.ResumeCalls) == 0 {
		return types.TeamTurnResult{
			Turn: req.TeamTurn,
			Next: &types.Route{Action: types.NextWaitTool},
			CallResults: map[string]types.CallResult{
				"agent-a": {
					Status:       types.TurnWaitingTool,
					CallTurnID:   "tt:a",
					AgentID:      "a",
					TaskID:       "task-a",
					CheckpointID: "checkpoint-a",
					Next:         &types.Route{Action: types.NextWaitTool},
				},
				"agent-b": {
					Status:       types.TurnWaitingTool,
					CallTurnID:   "tt:b",
					AgentID:      "b",
					TaskID:       "task-b",
					CheckpointID: "checkpoint-b",
					Next:         &types.Route{Action: types.NextWaitTool},
				},
			},
			PendingToolTasks: []types.PendingToolTask{
				{CallID: "agent-a", CallTurnID: "tt:a", AgentID: "a", TaskID: "task-a", CheckpointID: "checkpoint-a", Status: types.TurnWaitingTool},
				{CallID: "agent-b", CallTurnID: "tt:b", AgentID: "b", TaskID: "task-b", CheckpointID: "checkpoint-b", Status: types.TurnWaitingTool},
			},
		}, nil
	}
	return types.TeamTurnResult{
		Turn: req.TeamTurn,
		Next: &types.Route{Action: types.NextProceed},
		CallResults: map[string]types.CallResult{
			"agent-a": {Status: types.TurnCompleted, Reply: "a resumed"},
			"agent-b": {Status: types.TurnCompleted, Reply: "b resumed"},
		},
		Reply: "all agents resumed",
	}, nil
}

func aggregateResumeDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID:          "aggregate",
			EntryTeamID: "entry",
			Teams: map[string]types.FlowTeamBinding{
				"entry": {ID: "entry", TeamID: "entry-team"},
			},
		},
		Teams: map[string]types.Team{
			"entry-team": {ID: "entry-team"},
		},
	}
}

func TestRuntimeResumeAggregatesMultipleToolTasks(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	now := time.Now().UTC()
	for _, id := range []string{"task-a", "task-b"} {
		require.NoError(t, tasks.Save(context.Background(), types.ToolTask{
			ID: id, Status: types.ToolTaskCompleted, Progress: 1,
			UpdatedAt: now,
		}))
	}
	teamRuntime := &aggregateResumeTeamRuntime{}
	runtime := newTestRuntime(aggregateResumeDefinitions(), teamRuntime, sessions, nil)
	runtime.SetTaskStore(tasks)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "aggregate", Input: "run both agents",
	})
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingTool, first.Session.Status)
	require.Len(t, first.PendingToolTasks, 2)

	resumed, err := runtime.Resume(context.Background(), first.Session.ID, "")
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, resumed.Session.Status)
	require.Equal(t, 1, teamRuntime.resumes)
	require.Len(t, teamRuntime.lastReq.ResumeCalls, 2)
	require.Contains(t, resumed.Reply, "all agents resumed")
}

func TestRuntimeResumeWaitsUntilAllToolTasksAreTerminal(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	now := time.Now().UTC()
	require.NoError(t, tasks.Save(context.Background(), types.ToolTask{
		ID: "task-a", Status: types.ToolTaskCompleted, UpdatedAt: now,
	}))
	require.NoError(t, tasks.Save(context.Background(), types.ToolTask{
		ID: "task-b", Status: types.ToolTaskRunning, UpdatedAt: now,
	}))
	teamRuntime := &aggregateResumeTeamRuntime{}
	runtime := newTestRuntime(aggregateResumeDefinitions(), teamRuntime, sessions, nil)
	runtime.SetTaskStore(tasks)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{FlowID: "aggregate"})
	require.NoError(t, err)
	waiting, err := runtime.Resume(context.Background(), first.Session.ID, "")
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingTool, waiting.Session.Status)
	require.Len(t, waiting.PendingToolTasks, 2)
	assert.Equal(t, 0, teamRuntime.resumes)
}

type approvalTeamRuntime struct {
	resumed bool
}

func (r *approvalTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	if req.ResumeApproval != nil {
		r.resumed = true
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "approved tool completed",
			Next:  &types.Route{Action: types.NextProceed},
			CallResults: map[string]types.CallResult{
				"danger": {
					Status:   types.TurnCompleted,
					Reply:    "approved",
					Approval: req.ResumeApproval,
				},
			},
		}, nil
	}
	return types.TeamTurnResult{
		Turn: types.TeamTurn{
			ID:         req.TeamTurn.ID,
			TeamID:     req.TeamTurn.TeamID,
			StopReason: types.StopEndTurn,
			Awaiting:   types.AwaitingApproval,
		},
		Next: &types.Route{Action: types.NextWaitApproval},
		CallResults: map[string]types.CallResult{
			"danger": {
				Status:       types.TurnWaitingApproval,
				CallTurnID:   "tt:danger",
				CheckpointID: "cp-danger",
				PendingApproval: &types.AgentPendingApproval{
					RequestID:  "approval-1",
					CallID:     "danger",
					ToolCallID: "tool-1",
					ToolName:   "Bash",
					Reason:     "dangerous command",
				},
				Next: &types.Route{Action: types.NextWaitApproval},
			},
		},
		PendingApprovals: []types.AgentPendingApproval{{
			RequestID:  "approval-1",
			CallID:     "danger",
			ToolCallID: "tool-1",
			ToolName:   "Bash",
			Reason:     "dangerous command",
		}},
	}, nil
}

func TestRuntimeResumeApprovalResumesWaitingAgentCall(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	teamRuntime := &approvalTeamRuntime{}
	runtime := newTestRuntime(aggregateResumeDefinitions(), teamRuntime, sessions, nil)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "aggregate", Input: "run dangerous tool",
	})
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingApproval, first.Session.Status)
	require.Len(t, first.PendingApprovals, 1)

	resumed, err := runtime.ResumeApproval(
		context.Background(), first.Session.ID, "approval-1", true, "approved by tester",
	)
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, resumed.Session.Status)
	require.True(t, teamRuntime.resumed)
	require.Contains(t, resumed.Reply, "approved tool completed")
}

func TestRuntimeResumeApprovalPreservesAuditingFields(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	teamRuntime := &approvalTeamRuntime{}
	runtime := newTestRuntime(aggregateResumeDefinitions(), teamRuntime, sessions, nil)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "aggregate", Input: "run dangerous tool",
	})
	require.NoError(t, err)
	decision := types.HITLResponse{
		RequestID:  "approval-1",
		Approved:   true,
		Reason:     "approved by operator",
		ApproverID: "operator-7",
		Approver:   "QA Operator",
		Channel:    "stream-json",
	}
	resumed, err := runtime.ResumeApprovalWithResponse(context.Background(), first.Session.ID, decision)
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, resumed.Session.Status)

	require.NotEmpty(t, resumed.TeamResults)
	var approval *types.HITLResponse
	for _, teamResult := range resumed.TeamResults {
		if callResult, ok := teamResult.CallResults["danger"]; ok && callResult.Approval != nil {
			approval = callResult.Approval
			break
		}
	}
	require.NotNil(t, approval)
	require.Equal(t, "operator-7", approval.ApproverID)
	require.Equal(t, "stream-json", approval.Channel)
}

func TestRuntimeResumeApprovalRejectsUnknownApproval(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	runtime := newTestRuntime(aggregateResumeDefinitions(), &approvalTeamRuntime{}, sessions, nil)

	first, err := runtime.Start(context.Background(), types.StartFlowRequest{
		FlowID: "aggregate", Input: "run dangerous tool",
	})
	require.NoError(t, err)
	_, err = runtime.ResumeApproval(context.Background(), first.Session.ID, "unknown-approval", true, "")
	require.ErrorContains(t, err, "not pending")
}

func TestRuntimeRecoveryStatusFindsInterruptedCall(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-interrupted"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning, CreatedAt: now, UpdatedAt: now}},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-1",
		},
		Payload: map[string]any{"input": "fix it"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-1",
			TeamID:        "verify",
			TeamTurnID:    "tt-1",
		},
		Payload: map[string]any{"input": "fix it"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventCommandTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-1",
			TeamID:        "verify",
			TeamTurnID:    "tt-1",
			CallID:        "test",
			CallTurnID:    "mt-1",
			CallType:      types.CallCommand,
		},
		Payload: map[string]any{"input": "fix it"},
	}))

	status, err := runtime.RecoveryStatus(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, types.SessionInterrupted, status.Session.Status)
	require.Len(t, status.Interrupted, 1)
	require.Equal(t, "mt-1", status.Interrupted[0].CallTurnID)
}

func TestRuntimeBlocksNormalInputUntilInterruptedExecutionIsRecovered(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-interrupted-input"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning, CreatedAt: now, UpdatedAt: now}},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-input",
		},
		Payload: map[string]any{"input": "original input"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-input",
			TeamID:        "verify",
			TeamTurnID:    "tt-input",
		},
		Payload: map[string]any{"input": "original input"},
	}))

	_, err := runtime.HandleInput(context.Background(), sessionID, "new input")
	require.ErrorContains(t, err, "unfinished execution")
}

// A FlowTurn started by a wake-up records no TeamID, so retry has nothing to
// re-run and coordinate is the only action left: it goes back to the entry
// Team named by the Flow instead of to a Team the turn never recorded.
func TestRuntimeRecoveryCoordinateAcceptsInterruptedFlowTurnWithoutTeam(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, sessionWriter, nil)

	session := seedMailboxSession(t, runtime, "fs-interrupted-coordinate", types.SessionRunning)
	require.NoError(t, appendTestEvent(sessionWriter, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: session.ID,
			FlowTurnID:    "ft-bare",
		},
		Payload: map[string]any{"input": ""},
	}))

	status, err := runtime.RecoveryStatus(context.Background(), session.ID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.Equal(t, "flow_turn", status.Interrupted[0].Kind)
	require.Empty(t, status.Interrupted[0].TeamID)

	_, err = runtime.Recover(context.Background(), session.ID, types.RecoveryRequest{
		Action:       types.RecoveryCoordinate,
		TargetTurnID: "ft-bare",
	})
	require.NoError(t, err)

	var final types.RecoveryStatus
	require.Eventually(t, func() bool {
		final, err = runtime.RecoveryStatus(context.Background(), session.ID)
		return err == nil && len(final.Interrupted) == 0 && final.Session.Status == types.SessionIdle
	}, 5*time.Second, 20*time.Millisecond)
}

func TestRuntimeRecoveryRetryRequiresExplicitSideEffectPermission(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-retry-policy"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning, CreatedAt: now, UpdatedAt: now}},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-retry",
		},
		Payload: map[string]any{"input": "retry input"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-retry",
			TeamID:        "verify",
			TeamTurnID:    "tt-retry",
		},
		Payload: map[string]any{"input": "retry input"},
	}))

	_, err := runtime.Recover(context.Background(), sessionID, types.RecoveryRequest{
		Action:       types.RecoveryRetry,
		TargetTurnID: "tt-retry",
	})
	require.ErrorContains(t, err, "allow_side_effect_replay")
}

func TestRuntimeRecoveryRetryRunsContainingTeamAndMarksRecoveryComplete(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-retry"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning, CreatedAt: now, UpdatedAt: now}},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-retry",
		},
		Payload: map[string]any{"input": "retry input"},
	}))
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-retry",
			TeamID:        "verify",
			TeamTurnID:    "tt-retry",
		},
		Payload: map[string]any{"input": "retry input"},
	}))

	_, err := runtime.Recover(context.Background(), sessionID, types.RecoveryRequest{
		Action:                types.RecoveryRetry,
		TargetTurnID:          "tt-retry",
		AllowSideEffectReplay: true,
		Input:                 "retry verify",
	})
	require.NoError(t, err)

	/* A retry runs as a turn, so its answer arrives on the session stream rather
	 * than on this response: wait for the recovery to be recorded instead of
	 * reading it off the call. */
	/* While the retry runs, the status is empty by design (a turn this process is
	 * running is not an interruption), so waiting for "no interrupted entries"
	 * alone would return before the turn finished. Wait for the turn to settle. */
	var final types.RecoveryStatus
	require.Eventually(t, func() bool {
		final, err = runtime.RecoveryStatus(context.Background(), sessionID)
		return err == nil && len(final.Interrupted) == 0 && final.Session.Status == types.SessionIdle
	}, 5*time.Second, 20*time.Millisecond)
}

// Startup reconciliation has to cover the session the previous process was
// running when it died: that session is updated seconds before the restart, so a
// window measured backwards from "now" misses exactly the case it exists for.
func TestReconcileInterruptedMarksSessionsFromBeforeThisProcess(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	startedAt := runtime.startedAt
	require.False(t, startedAt.IsZero())

	seed := func(sessionID string, updatedAt time.Time, flowTurnID string) {
		require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowSessionCreated,
				FlowSessionID: sessionID,
			},
			Payload: map[string]any{"session": types.FlowSession{
				ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning,
				CreatedAt: updatedAt, UpdatedAt: updatedAt,
			}},
		}))
		require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowTurnStarted,
				FlowSessionID: sessionID,
				FlowTurnID:    flowTurnID,
			},
			Payload: map[string]any{"input": "half a turn"},
		}))
	}

	// Deliberately one second before the process started: this is the shape of a
	// session that was running when the previous process was killed.
	seed("fs-before", startedAt.Add(-time.Second), "ft-before")
	// Updated after this process took over: someone else is running it.
	seed("fs-after", startedAt.Add(time.Minute), "ft-after")

	marked := runtime.ReconcileInterrupted(context.Background(), []string{"fs-before", "fs-after"})
	require.Equal(t, 1, marked)

	// The persisted status is what matters here: RecoveryStatus derives
	// "interrupted" from the event stream on read, so it reports that for both
	// sessions. What this test guards is which one got written down.
	persisted := func(sessionID string) types.SessionStatus {
		replay, err := sessionWriter.Replay(context.Background(), sessionID)
		require.NoError(t, err)
		status := types.SessionStatus("")
		for _, event := range replay.Events {
			if event.Type != types.EventFlowSessionUpdated {
				continue
			}
			switch session := event.Payload["session"].(type) {
			case types.FlowSession:
				status = session.Status
			case map[string]any:
				if value, ok := session["status"].(string); ok {
					status = types.SessionStatus(value)
				}
			}
		}
		return status
	}
	require.Equal(t, types.SessionInterrupted, persisted("fs-before"))
	require.NotEqual(t, types.SessionInterrupted, persisted("fs-after"))
}

func appendTestEvent(writer storage.SessionWriter, sessionID string, event storage.SessionEvent) error {
	_, err := writer.Append(context.Background(), sessionID, storage.LayerFlow, event)
	return err
}

// TestRuntimeHandleInputRejectsWaitingTool is the guard for a session parked on
// an async Tool task. A fresh turn started through HandleInput never consults
// pendingTeamResume, so it would run a new turn while the pending task keeps
// running; when that task finally completes, no one consumes its result and the
// wake-up is dropped. Resume is the only path that collects pending Tool
// results, so waiting_tool is rejected here like waiting_approval.
func TestRuntimeHandleInputRejectsWaitingTool(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	require.NoError(t, tasks.Save(ctx, types.ToolTask{
		ID: "task-a", Status: types.ToolTaskRunning, UpdatedAt: time.Now().UTC(),
	}))
	// The fixture declares two pending tasks; both have to exist for the session
	// to be resumable at all. A missing record is a different case — the session
	// is not resumable and is reported as interrupted — and is covered by
	// TestOrphanedWaitingTeamIsReportedAsInterrupted.
	require.NoError(t, tasks.Save(ctx, types.ToolTask{
		ID: "task-b", Status: types.ToolTaskRunning, UpdatedAt: time.Now().UTC(),
	}))
	teamRuntime := &aggregateResumeTeamRuntime{}
	runtime := newTestRuntime(aggregateResumeDefinitions(), teamRuntime, sessions, nil)
	runtime.SetTaskStore(tasks)

	first, err := runtime.Start(ctx, types.StartFlowRequest{FlowID: "aggregate"})
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingTool, first.Session.Status)
	runsBefore := teamRuntime.runs

	_, err = runtime.HandleInput(ctx, first.Session.ID, "forget the tool, do something else")
	require.Error(t, err)
	require.Contains(t, err.Error(), "waiting for a Tool")
	require.Equal(t, runsBefore, teamRuntime.runs, "no new turn must run while a Tool task is pending")

	status, err := runtime.Status(ctx, first.Session.ID)
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingTool, status.Status, "the session must stay resumable")
}

// Every idle turn is "waiting for user" once derived from the session status,
// which made the terminal event drop the answer for ordinary replies: consumers
// that read the event (a chat transport, not the page) got an empty result. The
// reply is dropped only when the Team says it stopped to ask.
func TestTurnEndedPublishesOrdinaryReply(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-finish"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{
			ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning,
			CreatedAt: now, UpdatedAt: now,
		}},
	}))

	_, err := runtime.finishTurn(context.Background(), types.FlowTurnResult{
		Session: types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning},
		Turn:    types.FlowTurn{ID: "ft-finish", FlowSessionID: sessionID},
		Reply:   "the answer",
	}, types.SessionIdle, nil)
	require.NoError(t, err)

	replay, err := sessionWriter.Replay(context.Background(), sessionID)
	require.NoError(t, err)
	var ended map[string]any
	for _, event := range replay.Events {
		if event.Type == types.EventFlowTurnEnded {
			ended = event.Payload
		}
	}
	require.NotNil(t, ended)
	reply, _ := ended["reply"].(string)
	require.Equal(t, "the answer", reply, "an ordinary answer must be published on the terminal event")
	require.Equal(t, string(types.AwaitingUser), ended["awaiting"])
}

// A turn that stopped to ask carries the Tool's confirmation, not an answer: the
// question itself travels in pending_input, so the reply is dropped.
func TestTurnEndedDropsReplyWhenTeamAsks(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	sessionWriter := storage.NewJSONLSessionWriter(fileStore)
	runtime := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, sessionWriter, nil)

	sessionID := "fs-ask"
	now := time.Now().UTC()
	require.NoError(t, appendTestEvent(sessionWriter, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": types.FlowSession{
			ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning,
			CreatedAt: now, UpdatedAt: now,
		}},
	}))

	_, err := runtime.finishTurn(context.Background(), types.FlowTurnResult{
		Session: types.FlowSession{ID: sessionID, FlowID: "code-fix", Status: types.SessionRunning},
		Turn: types.FlowTurn{
			ID: "ft-ask", FlowSessionID: sessionID,
			Awaiting: types.AwaitingUser,
		},
		Reply: "I need your answer to continue.",
	}, types.SessionIdle, nil)
	require.NoError(t, err)

	replay, err := sessionWriter.Replay(context.Background(), sessionID)
	require.NoError(t, err)
	var ended map[string]any
	for _, event := range replay.Events {
		if event.Type == types.EventFlowTurnEnded {
			ended = event.Payload
		}
	}
	require.NotNil(t, ended)
	reply, _ := ended["reply"].(string)
	require.Empty(t, reply)
}
