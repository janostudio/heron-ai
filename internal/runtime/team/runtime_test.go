package team

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/runtime/call"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type fakeCallExecutor struct {
	callType types.CallType
	mu       sync.Mutex
	started  map[string]time.Time
	records  map[string][]types.SharedRecord
}

func newFakeCallExecutor(callType types.CallType) *fakeCallExecutor {
	return &fakeCallExecutor{
		callType: callType,
		started:  make(map[string]time.Time),
		records:  make(map[string][]types.SharedRecord),
	}
}

func (e *fakeCallExecutor) Type() types.CallType {
	return e.callType
}

func (e *fakeCallExecutor) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	e.mu.Lock()
	e.started[req.Call.ID] = time.Now()
	e.mu.Unlock()

	if req.Call.ID == "synthesize" {
		if len(req.Records) != 2 {
			return types.CallResult{
				Status: types.TurnFailed,
				Error:  fmt.Sprintf("expected 2 input records, got %d", len(req.Records)),
			}, nil
		}
	}

	recordName := req.Call.Output.Record
	var records []types.SharedRecord
	if recordName != "" {
		record := types.SharedRecord{
			RecordID: fmt.Sprintf("record-%s", req.Call.ID),
			Kind:     "test",
			Name:     recordName,
			Scope:    types.RecordScopeTeam,
			Summary:  req.Call.ID + " completed",
			Status:   types.RecordActive,
			Revision: 1,
		}
		records = []types.SharedRecord{record}
		e.mu.Lock()
		e.records[req.Call.ID] = records
		e.mu.Unlock()
	}

	return types.CallResult{
		Status:  types.TurnCompleted,
		Reply:   req.Call.ID + " completed",
		Records: records,
		Next:    &types.Route{Action: types.NextProceed},
	}, nil
}

func TestRuntimeRunsIndependentCallsInParallelAndUsesDependencies(t *testing.T) {
	executor := newFakeCallExecutor(types.CallCommand)
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, nil)

	req := types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "review"},
		Team: types.Team{
			ID: "review",
			Calls: map[string]types.Call{
				"security": {
					ID:   "security",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "security-check",
					},
					Output: types.OutputSpec{
						Record: "SecurityReview",
					},
				},
				"performance": {
					ID:   "performance",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "performance-check",
					},
					Output: types.OutputSpec{
						Record: "PerformanceReview",
					},
				},
				"synthesize": {
					ID:   "synthesize",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "synthesize-review",
					},
					DependsOn: []string{"security", "performance"},
					Inputs: types.InputSpec{
						Records: []types.InputBinding{
							{From: "security", Record: "SecurityReview"},
							{From: "performance", Record: "PerformanceReview"},
						},
					},
					Output: types.OutputSpec{
						Record: "ReviewReport",
					},
				},
			},
			Output: types.OutputSpec{
				From:   "synthesize",
				Record: "ReviewReport",
			},
		},
	}

	result, err := runtime.Run(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, types.NextProceed, result.Next.Action)
	require.Equal(t, []string{"record-synthesize"}, result.Turn.RecordIDs)
	require.Contains(t, result.Reply, "synthesize completed")
	require.Len(t, result.CallResults, 3)
	require.Contains(t, executor.records["security"][0].Name, "SecurityReview")
	require.Contains(t, executor.records["performance"][0].Name, "PerformanceReview")

	executor.mu.Lock()
	securityStarted := executor.started["security"]
	performanceStarted := executor.started["performance"]
	synthesizeStarted := executor.started["synthesize"]
	executor.mu.Unlock()
	require.False(t, securityStarted.IsZero())
	require.False(t, performanceStarted.IsZero())
	require.False(t, synthesizeStarted.IsZero())
	require.True(t, synthesizeStarted.After(securityStarted))
	require.True(t, synthesizeStarted.After(performanceStarted))
}

func TestBuildCallInputKeepsRawUserInputAndDoesNotDuplicatePromptSections(t *testing.T) {
	configured := types.Call{
		ID: "answer",
		Inputs: types.InputSpec{
			UserMessage: true,
			Records:     []types.InputBinding{{Record: "Report"}},
		},
	}
	input := buildCallInput(
		"Please inspect the project.",
		[]types.SharedRecord{{
			Name:    "Report",
			Kind:    "test",
			Summary: "fixture is ready",
		}},
		nil,
		configured,
	)
	require.Equal(t, "Please inspect the project.", input)
	require.NotContains(t, input, "## Input")
	require.NotContains(t, input, "## Shared Records")
}

func TestBuildCallInputOmitsUserInputWhenCallDoesNotRequestIt(t *testing.T) {
	input := buildCallInput(
		"do not leak this",
		nil,
		nil,
		types.Call{ID: "summarize", Inputs: types.InputSpec{
			Records: []types.InputBinding{{Record: "Report"}},
		}},
	)
	require.Empty(t, input)
}

func TestRuntimeReturnsCoordinateWhenCallFails(t *testing.T) {
	executor := &failingCallExecutor{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, nil)

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		Team: types.Team{
			ID: "verify",
			Calls: map[string]types.Call{
				"test": {
					ID:   "test",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "test-command",
					},
				},
			},
		},
	})
	require.Error(t, err)
	require.Equal(t, types.NextCoordinate, result.Next.Action)
	require.Contains(t, result.Error, "test failed")
}

func TestRuntimeLimitsCallsPerTeamTurnNotAcrossFlow(t *testing.T) {
	executor := newFakeCallExecutor(types.CallCommand)
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, nil)

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		Team: types.Team{
			ID: "diagnose",
			Calls: map[string]types.Call{
				"snapshot": {
					ID:   "snapshot",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "snapshot",
					},
				},
				"explore": {
					ID:   "explore",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "explore",
					},
				},
				"inspect": {
					ID:        "inspect",
					Type:      types.CallCommand,
					DependsOn: []string{"snapshot", "explore"},
					Command: &types.CommandSpec{
						Command: "inspect",
					},
				},
			},
		},
		Limits: types.RuntimeLimits{
			MaxCallsPerTeamTurn: 2,
			MaxParallel:         2,
		},
	})
	require.ErrorContains(t, err, "team turn exceeded max calls: 2")
	// A backstop has to name the Team and what already ran: the count alone
	// does not tell the reader which Call list to trim.
	require.ErrorContains(t, err, "already ran")
	require.Contains(t, err.Error(), "snapshot")
	require.Contains(t, err.Error(), "explore")
	require.Equal(t, types.NextCoordinate, result.Next.Action)
}

type waitingCallExecutor struct {
	mu       sync.Mutex
	executed []string
}

func (e *waitingCallExecutor) Type() types.CallType {
	return types.CallAgent
}

func (e *waitingCallExecutor) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	e.mu.Lock()
	e.executed = append(e.executed, req.Call.ID)
	e.mu.Unlock()
	if req.ResumeTaskID != "" {
		return types.CallResult{
			Status:     types.TurnCompleted,
			CallTurnID: req.CallTurnID,
			AgentID:    req.Call.AgentID,
			Reply:      req.Call.ID + " resumed",
			Next:       &types.Route{Action: types.NextProceed},
		}, nil
	}
	return types.CallResult{
		Status:       types.TurnWaitingTool,
		CallTurnID:   req.CallTurnID,
		AgentID:      req.Call.AgentID,
		TaskID:       "task-" + req.Call.ID,
		CheckpointID: "checkpoint-" + req.Call.ID,
		Checkpoint: &types.AgentCheckpoint{
			ID:          "checkpoint-" + req.Call.ID,
			AgentID:     req.Call.AgentID,
			AgentTurnID: req.AgentTurnID,
			CallID:      req.Call.ID,
		},
		Next: &types.Route{Action: types.NextWaitTool},
	}, nil
}

func TestRuntimeAggregatesParallelWaitingToolCalls(t *testing.T) {
	executor := &waitingCallExecutor{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, map[string]types.AgentConfig{
		"agent-a": {},
		"agent-b": {},
	})

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		TeamTurn: types.TeamTurn{ID: "tt-wait", TeamID: "parallel"},
		Team: types.Team{
			ID: "parallel",
			Calls: map[string]types.Call{
				"a": {ID: "a", Type: types.CallAgent, AgentID: "agent-a"},
				"b": {ID: "b", Type: types.CallAgent, AgentID: "agent-b"},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, types.AwaitingTool, result.Turn.Awaiting)
	require.Equal(t, types.NextWaitTool, result.Next.Action)
	require.Len(t, result.PendingToolTasks, 2)
	require.Len(t, result.CallResults, 2)
	assert.Contains(t, result.PendingToolTasks, types.PendingToolTask{
		CallID: "a", CallTurnID: "tt-wait:a", AgentID: "agent-a",
		AgentTurnID: "tt-wait:a", TaskID: "task-a", CheckpointID: "checkpoint-a",
		Status: types.TurnWaitingTool,
	})
}

func TestRuntimeAggregateResumeSkipsCompletedSiblingCall(t *testing.T) {
	executor := &waitingCallExecutor{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, map[string]types.AgentConfig{
		"agent-a": {},
		"agent-b": {},
	})

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		TeamTurn: types.TeamTurn{ID: "tt-resume", TeamID: "parallel"},
		Team: types.Team{
			ID: "parallel",
			Calls: map[string]types.Call{
				"a": {ID: "a", Type: types.CallAgent, AgentID: "agent-a"},
				"b": {ID: "b", Type: types.CallAgent, AgentID: "agent-b"},
			},
		},
		ResumeResults: map[string]types.CallResult{
			"a": {
				Status:     types.TurnCompleted,
				CallTurnID: "tt-resume:a",
				AgentID:    "agent-a",
				Reply:      "a already completed",
				Next:       &types.Route{Action: types.NextProceed},
			},
		},
		ResumeCalls: map[string]types.TeamCallResume{
			"b": {
				CallTurnID:   "tt-resume:b",
				CheckpointID: "checkpoint-b",
				TaskID:       "task-b",
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, types.StopEndTurn, result.Turn.StopReason)
	require.Len(t, result.CallResults, 2)
	assert.Equal(t, "a already completed", result.CallResults["a"].Reply)
	assert.Equal(t, "b resumed", result.CallResults["b"].Reply)
	executor.mu.Lock()
	defer executor.mu.Unlock()
	assert.Equal(t, []string{"b"}, executor.executed)
}

type failingCallExecutor struct{}

func (e *failingCallExecutor) Type() types.CallType {
	return types.CallCommand
}

func (e *failingCallExecutor) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	return types.CallResult{
		Status: types.TurnFailed,
		Error:  req.Call.ID + " failed",
	}, nil
}

// spawnPublishingRunner simulates an Agent whose Spawn tool publishes two
// downstream records through the collector injected by the Agent executor.
type spawnPublishingRunner struct {
	mu              sync.Mutex
	verifierRecords string
	verifierRan     bool
}

func (r *spawnPublishingRunner) Run(ctx context.Context, _ types.AgentConfig, req types.AgentRequest) (*types.AgentResult, error) {
	switch req.CallID {
	case "fixer":
		collector := agentstore.RecordCollectorFromContext(ctx)
		if collector == nil || !collector.Enabled() {
			return &types.AgentResult{Status: types.TurnFailed, Error: "spawn collector missing"}, nil
		}
		collector.Add("spawn_result", "fixed a.go", map[string]any{"key": "e-1"})
		collector.Add("spawn_result", "fixed b.go", map[string]any{"key": "e-2"})
		return &types.AgentResult{Status: types.TurnCompleted, Reply: "spawned fixes done"}, nil
	case "verifier":
		r.mu.Lock()
		r.verifierRan = true
		for _, block := range req.ContextBlocks {
			if block.Kind == "records" {
				r.verifierRecords = block.Text
			}
		}
		r.mu.Unlock()
		return &types.AgentResult{Status: types.TurnCompleted, Reply: "verified"}, nil
	}
	return &types.AgentResult{Status: types.TurnFailed, Error: "unexpected call " + req.CallID}, nil
}

func (r *spawnPublishingRunner) recordsSeen() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.verifierRecords, r.verifierRan
}

func TestRuntimeDeliversSpawnRecordsToDownstreamCall(t *testing.T) {
	runner := &spawnPublishingRunner{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(call.NewAgentExecutor(runner)))
	runtime := newTestRuntime(registry, map[string]types.AgentConfig{
		"fix-agent":    {Name: "fix-agent"},
		"verify-agent": {Name: "verify-agent"},
	})

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "fix-team"},
		Team: types.Team{
			ID: "fix-team",
			Calls: map[string]types.Call{
				"fixer": {
					ID:        "fixer",
					Type:      types.CallAgent,
					AgentID:   "fix-agent",
					DependsOn: nil,
					Output:    types.OutputSpec{Record: "FixReport"},
				},
				"verifier": {
					ID:        "verifier",
					Type:      types.CallAgent,
					AgentID:   "verify-agent",
					DependsOn: []string{"fixer"},
					Inputs: types.InputSpec{
						Records: []types.InputBinding{
							{From: "fixer", Record: "FixReport"},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, types.NextProceed, result.Next.Action)

	// The fixer call publishes its own record plus both spawned children's
	// records under the same name.
	fixerRecords := result.CallResults["fixer"].Records
	require.Len(t, fixerRecords, 3)
	assert.Equal(t, "agent_result", fixerRecords[0].Kind)
	assert.Equal(t, "spawn_result", fixerRecords[1].Kind)
	assert.Equal(t, "spawn_result", fixerRecords[2].Kind)
	assert.Equal(t, "FixReport", fixerRecords[1].Name)
	assert.Equal(t, "fixer", fixerRecords[1].Producer.CallID)

	// The downstream call receives all same-name records through its input
	// binding and sees the spawned children's data.
	recordsJSON, ran := runner.recordsSeen()
	require.True(t, ran)
	assert.Contains(t, recordsJSON, "e-1")
	assert.Contains(t, recordsJSON, "e-2")
	assert.Contains(t, recordsJSON, "spawned fixes done")
}

// partialFailingExecutor models a Team whose first call did the work (and
// published ChangeSet) and whose follow-up gate failed.
type partialFailingExecutor struct{}

func (e *partialFailingExecutor) Type() types.CallType { return types.CallCommand }

func (e *partialFailingExecutor) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	if req.Call.ID == "fix" {
		return types.CallResult{
			Status: types.TurnCompleted,
			Reply:  "已提交并创建 PR #306",
			Records: []types.SharedRecord{{
				RecordID: "record-fix",
				Kind:     "change",
				Name:     "ChangeSet",
				Scope:    types.RecordScopeTeam,
				Status:   types.RecordActive,
			}},
			Next: &types.Route{Action: types.NextProceed},
		}, nil
	}
	return types.CallResult{Status: types.TurnFailed, Error: "exit status 2"}, nil
}

func TestRuntimeKeepsCompletedCallsWhenALaterCallFails(t *testing.T) {
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(&partialFailingExecutor{}))
	runtime := newTestRuntime(registry, nil)

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "coding"},
		Team: types.Team{
			ID: "coding",
			Calls: map[string]types.Call{
				"fix": {
					ID:      "fix",
					Type:    types.CallCommand,
					Command: &types.CommandSpec{Command: "fix"},
					Output:  types.OutputSpec{Record: "ChangeSet"},
				},
				"verify_write": {
					ID:        "verify_write",
					Type:      types.CallCommand,
					Command:   &types.CommandSpec{Command: "verify"},
					DependsOn: []string{"fix"},
				},
			},
			Output: types.OutputSpec{From: "fix", Record: "ChangeSet"},
		},
	})
	require.Error(t, err)
	require.Equal(t, types.StopFailed, result.Turn.StopReason)
	require.Contains(t, result.Error, "verify_write")
	require.Contains(t, result.Reply, "已提交并创建 PR #306",
		"a failed follow-up call must not hide the reply of a completed one")
	require.Len(t, result.Records, 1)
	require.Equal(t, "ChangeSet", result.Records[0].Name)
	require.Equal(t, "已提交并创建 PR #306", result.CallResults["fix"].Reply)
}

// A call waiting on an external event must not strand its running siblings:
// the turn still returns as waiting, but only after the in-flight call's
// result is recorded.
func TestRuntimeDrainsInFlightCallsWhenSiblingWaits(t *testing.T) {
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(&waitingCallExecutor{}))
	require.NoError(t, registry.Register(&slowFinisherExecutor{}))
	runtime := newTestRuntime(registry, map[string]types.AgentConfig{
		"agent-a": {},
	})

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		TeamTurn: types.TeamTurn{ID: "tt-drain", TeamID: "parallel"},
		Team: types.Team{
			ID: "parallel",
			Calls: map[string]types.Call{
				"waiting": {ID: "waiting", Type: types.CallAgent, AgentID: "agent-a"},
				"finisher": {
					ID:   "finisher",
					Type: types.CallCommand,
					Command: &types.CommandSpec{
						Command: "finisher",
					},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, types.AwaitingTool, result.Turn.Awaiting)
	require.Equal(t, types.NextWaitTool, result.Next.Action)
	require.Equal(t, types.TurnCompleted, result.CallResults["finisher"].Status)
	require.Len(t, result.PendingToolTasks, 1)
	require.Equal(t, "waiting", result.PendingToolTasks[0].CallID)
}

type slowFinisherExecutor struct{}

func (e *slowFinisherExecutor) Type() types.CallType { return types.CallCommand }

func (e *slowFinisherExecutor) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	time.Sleep(20 * time.Millisecond)
	return types.CallResult{
		Status: types.TurnCompleted,
		Reply:  "finisher done",
		Next:   &types.Route{Action: types.NextProceed},
	}, nil
}

// A call whose dependencies are satisfied must start without waiting for
// unrelated calls that are still running.
func TestRuntimeStartsDependentCallWhenItsDependencyCompletes(t *testing.T) {
	executor := &eagerScheduleExecutor{
		afterFastStarted: make(chan struct{}),
		releaseSlow:      make(chan struct{}),
		slowFinished:     make(chan struct{}),
	}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	runtime := newTestRuntime(registry, nil)

	req := types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "check"},
		Team: types.Team{
			ID: "check",
			Calls: map[string]types.Call{
				"fast": {
					ID:      "fast",
					Type:    types.CallCommand,
					Command: &types.CommandSpec{Command: "fast"},
				},
				"slow": {
					ID:      "slow",
					Type:    types.CallCommand,
					Command: &types.CommandSpec{Command: "slow"},
				},
				"after_fast": {
					ID:        "after_fast",
					Type:      types.CallCommand,
					Command:   &types.CommandSpec{Command: "after-fast"},
					DependsOn: []string{"fast"},
				},
			},
		},
	}

	type runOutcome struct {
		result types.TeamTurnResult
		err    error
	}
	done := make(chan runOutcome, 1)
	go func() {
		result, err := runtime.Run(context.Background(), req)
		done <- runOutcome{result: result, err: err}
	}()

	select {
	case <-executor.afterFastStarted:
	case <-time.After(5 * time.Second):
		close(executor.releaseSlow)
		<-done
		t.Fatal("after_fast did not start while slow was still running")
	}
	select {
	case <-executor.slowFinished:
		t.Fatal("slow finished before after_fast started; the test did not hold slow")
	default:
	}
	close(executor.releaseSlow)

	out := <-done
	require.NoError(t, out.err)
	require.Equal(t, types.NextProceed, out.result.Next.Action)
	require.Equal(t, types.TurnCompleted, out.result.CallResults["fast"].Status)
	require.Equal(t, types.TurnCompleted, out.result.CallResults["slow"].Status)
	require.Equal(t, types.TurnCompleted, out.result.CallResults["after_fast"].Status)
}

type eagerScheduleExecutor struct {
	afterFastStarted chan struct{}
	afterFastOnce    sync.Once
	releaseSlow      chan struct{}
	slowFinished     chan struct{}
}

func (e *eagerScheduleExecutor) Type() types.CallType { return types.CallCommand }

func (e *eagerScheduleExecutor) Execute(ctx context.Context, req types.CallRequest) (types.CallResult, error) {
	switch req.Call.ID {
	case "fast":
		return types.CallResult{
			Status: types.TurnCompleted,
			Reply:  "fast done",
			Next:   &types.Route{Action: types.NextProceed},
		}, nil
	case "slow":
		select {
		case <-e.releaseSlow:
		case <-ctx.Done():
			return types.CallResult{Status: types.TurnFailed, Error: ctx.Err().Error()}, ctx.Err()
		}
		close(e.slowFinished)
		return types.CallResult{
			Status: types.TurnCompleted,
			Reply:  "slow done",
			Next:   &types.Route{Action: types.NextProceed},
		}, nil
	case "after_fast":
		e.afterFastOnce.Do(func() { close(e.afterFastStarted) })
		return types.CallResult{
			Status: types.TurnCompleted,
			Reply:  "after_fast done",
			Next:   &types.Route{Action: types.NextProceed},
		}, nil
	}
	return types.CallResult{Status: types.TurnFailed, Error: "unexpected call " + req.Call.ID}, nil
}

// A call that only reports a verdict must not turn work already done into a
// failed Team turn: with allow_failure the failure stays in CallResults and the
// reply names it, while the turn ends normally.
func TestRuntimeToleratesFailureWhenCallAllowsIt(t *testing.T) {
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(&partialFailingExecutor{}))
	runtime := newTestRuntime(registry, nil)

	result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "coding"},
		Team: types.Team{
			ID: "coding",
			Calls: map[string]types.Call{
				"fix": {
					ID:      "fix",
					Type:    types.CallCommand,
					Command: &types.CommandSpec{Command: "fix"},
					Output:  types.OutputSpec{Record: "ChangeSet"},
				},
				"verify_write": {
					ID:           "verify_write",
					Type:         types.CallCommand,
					Command:      &types.CommandSpec{Command: "verify"},
					DependsOn:    []string{"fix"},
					AllowFailure: true,
				},
			},
			Output: types.OutputSpec{From: "fix", Record: "ChangeSet"},
		},
	})

	require.NoError(t, err)
	require.Equal(t, types.StopEndTurn, result.Turn.StopReason)
	require.Empty(t, result.Error)
	require.Equal(t, types.TurnFailed, result.CallResults["verify_write"].Status)
	require.Contains(t, result.Reply, "已提交并创建 PR #306")
	require.Contains(t, result.Reply, "verify_write failed")
	require.Len(t, result.Records, 1)
	require.Equal(t, "ChangeSet", result.Records[0].Name)
}
