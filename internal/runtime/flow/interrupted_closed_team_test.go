package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestInterruptedExecutionsKeepsOnlyLatestTurnPerTeamSession(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Seq:           9,
				Type:          types.EventTeamTurnStarted,
				FlowTurnID:    "ft-1",
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-1",
				TeamID:        "work",
			},
			Payload: map[string]any{"input": "first attempt"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           10,
				Type:          types.EventAgentTurnStarted,
				FlowTurnID:    "ft-1",
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-1",
				TeamID:        "work",
				CallID:        "work",
				CallTurnID:    "tt-1:work",
				CallType:      types.CallAgent,
			},
			Payload: map[string]any{"input": "first attempt"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           19,
				Type:          types.EventTeamTurnStarted,
				FlowTurnID:    "ft-2",
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
			},
			Payload: map[string]any{"input": "retry attempt"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           20,
				Type:          types.EventAgentTurnStarted,
				FlowTurnID:    "ft-2",
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
				CallID:        "work",
				CallTurnID:    "tt-2:work",
				CallType:      types.CallAgent,
			},
			Payload: map[string]any{"input": "retry attempt"},
		},
	}

	got := interruptedExecutions(events, liveIndex{})
	require.Len(t, got, 1, "only the latest unfinished turn of an instance is actionable")
	require.Equal(t, "tt-2:work", got[0].CallTurnID)
}

func TestInterruptedExecutionsKeepsEarlierTurnWhenLaterAttemptFailed(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Seq:           9,
				Type:          types.EventTeamTurnStarted,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-1",
				TeamID:        "work",
			},
			Payload: map[string]any{"input": "first"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           10,
				Type:          types.EventAgentTurnStarted,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-1",
				TeamID:        "work",
				CallID:        "work",
				CallTurnID:    "tt-1:work",
				CallType:      types.CallAgent,
			},
			Payload: map[string]any{"input": "first"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           19,
				Type:          types.EventTeamTurnStarted,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
			},
			Payload: map[string]any{"input": "retry"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           20,
				Type:          types.EventAgentTurnStarted,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
				CallID:        "work",
				CallTurnID:    "tt-2:work",
				CallType:      types.CallAgent,
			},
			Payload: map[string]any{"input": "retry"},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           21,
				Type:          types.EventAgentTurnCompleted,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
				CallID:        "work",
				CallTurnID:    "tt-2:work",
				CallType:      types.CallAgent,
			},
			Payload: map[string]any{"call_result": map[string]any{"status": string(types.TurnFailed)}},
		},
		{
			EventHeader: types.EventHeader{
				Seq:           22,
				Type:          types.EventTeamTurnEnded,
				TeamSessionID: "fs-1:work:1",
				TeamTurnID:    "tt-2",
				TeamID:        "work",
			},
			Payload: map[string]any{"stop_reason": string(types.StopFailed), "awaiting": ""},
		},
	}

	got := interruptedExecutions(events, liveIndex{})
	require.Len(t, got, 1, "a failed retry must leave the earlier target retryable")
	require.Equal(t, "tt-1:work", got[0].CallTurnID)
}

type recoveryFakeTeamRuntime struct {
	mu           sync.Mutex
	analyzeRuns  []string
	callerTurns  int
	resumeCallID string
	resumeCkptID string
	started      chan struct{}
	release      chan struct{}
}

func (f *recoveryFakeTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	req.TeamTurn.StopReason = types.StopEndTurn
	switch req.TeamTurn.TeamID {
	case "analyze":
		f.mu.Lock()
		f.analyzeRuns = append(f.analyzeRuns, req.TeamSession.ID)
		f.resumeCallID = req.ResumeCallID
		f.resumeCkptID = req.ResumeCheckpointID
		started, release := f.started, f.release
		f.mu.Unlock()
		if started != nil {
			started <- struct{}{}
		}
		if release != nil {
			<-release
		}
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "analysis done",
			CallResults: map[string]types.CallResult{
				"analyze": {Status: types.TurnCompleted, ToolCalls: 1, AgentID: "analyst", Reply: "analysis done"},
			},
			Next: &types.Route{Action: types.NextProceed},
		}, nil
	case "dev-lead":
		f.mu.Lock()
		f.callerTurns++
		f.mu.Unlock()
		return types.TeamTurnResult{
			Turn:  req.TeamTurn,
			Reply: "final answer",
			Next:  &types.Route{Action: types.NextProceed},
		}, nil
	default:
		return types.TeamTurnResult{
			Turn: req.TeamTurn,
			Next: &types.Route{Action: types.NextFail, Reason: "unexpected team"},
		}, nil
	}
}

func recoveryTestDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID:          "code-fix",
			EntryTeamID: "dev-lead",
			Teams: map[string]types.FlowTeamBinding{
				"dev-lead": {ID: "dev-lead", TeamID: "dev-lead"},
				"analyze": {
					ID:        "analyze",
					TeamID:    "analyze",
					Lifecycle: types.TeamLifecycleIsolated,
					Inputs:    types.InputSpec{UserMessage: true},
				},
			},
		},
		Teams: map[string]types.Team{
			"dev-lead": {ID: "dev-lead"},
			"analyze":  {ID: "analyze"},
		},
	}
}

func TestRecoveryContinuesInterruptedDispatchedTeamFromDurableTask(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	transcripts := agent.NewFileTranscriptStore(files)
	teamRuntime := &recoveryFakeTeamRuntime{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	released := false
	defer func() {
		if !released {
			close(teamRuntime.release)
		}
	}()
	rt := newTestRuntime(recoveryTestDefinitions(), teamRuntime, sessions, nil)
	rt.SetTaskStore(tasks)
	rt.SetTranscriptStore(transcripts)

	sessionID := "fs-recover"
	seedMailboxSession(t, rt, sessionID, types.SessionIdle)
	teamSessionID := sessionID + ":analyze:1"
	dispatchedBy := &types.TeamSessionRef{
		TeamSessionID: sessionID + ":dev-lead",
		CallID:        "dev-lead",
		AgentTurnID:   "tt-parent:dev-lead",
	}
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionCreated,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID,
		},
		Payload: map[string]any{"team_session": types.TeamSession{
			ID:            teamSessionID,
			FlowSessionID: sessionID,
			TeamID:        "analyze",
			SessionSeq:    1,
			Lifecycle:     types.TeamLifecycleIsolated,
			TaskKey:       "task-1",
			DispatchedBy:  dispatchedBy,
			Status:        types.SessionRunning,
		}},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
		},
		Payload: map[string]any{"input": "do analysis"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
			CallID:        "analyze",
			CallTurnID:    "tt-analyze:analyze",
			CallType:      types.CallAgent,
		},
		Payload: map[string]any{"input": "do analysis"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentTurnProgress,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
			CallID:        "analyze",
			CallTurnID:    "tt-analyze:analyze",
			CallType:      types.CallAgent,
		},
		Payload: map[string]any{"checkpoint_id": "ckpt-1", "round": 2},
	}))
	require.NoError(t, tasks.Save(ctx, types.ToolTask{
		ID:            "task-run-1",
		FlowSessionID: sessionID,
		TeamID:        "dev-lead",
		CallID:        "dev-lead",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskFailed,
		Error:         "task was interrupted by process restart; explicit retry is required",
		Arguments: map[string]any{
			"flow_session_id": sessionID,
			"team_id":         "analyze",
			"caller_team":     "dev-lead",
			"call_id":         "dev-lead",
			"agent_turn_id":   "tt-parent:dev-lead",
			"task_key":        "task-1",
			"item":            "do analysis",
			"dispatched_at":   time.Now().UTC().Format(time.RFC3339Nano),
			"dispatched_by": map[string]any{
				"team_session_id": sessionID + ":dev-lead",
				"call_id":         "dev-lead",
				"agent_turn_id":   "tt-parent:dev-lead",
			},
		},
		CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{
		ID:            callerTranscriptID(sessionID, "dev-lead", "dev-lead"),
		FlowSessionID: sessionID,
		TeamID:        "dev-lead",
		CallID:        "dev-lead",
		Messages: []types.Message{
			{Role: "system", Content: "you are dev-lead"},
			{Role: "user", Content: "please analyze"},
		},
	}))

	status, err := rt.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.True(t, status.Interrupted[0].SafeToRetry, "the durable TeamRun task makes this retryable")

	_, err = rt.Recover(ctx, sessionID, types.RecoveryRequest{
		Action:                types.RecoveryRetry,
		TargetTurnID:          status.Interrupted[0].TeamTurnID,
		AllowSideEffectReplay: true,
	})
	require.NoError(t, err)

	select {
	case <-teamRuntime.started:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never started the dispatched team")
	}
	// While the resumed Team runs, the session must read as running to a page
	// that refreshes or polls, not as an ended session with work still going.
	runningStatus, err := rt.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.True(t, runningStatus.Running, "recovery execution must mark the session running")
	loaded, err := rt.loadSession(ctx, sessionID)
	require.NoError(t, err)
	require.Equal(t, types.SessionRunning, loaded.Status)
	close(teamRuntime.release)
	released = true

	require.Eventually(t, func() bool {
		teamRuntime.mu.Lock()
		defer teamRuntime.mu.Unlock()
		return len(teamRuntime.analyzeRuns) == 1 && teamRuntime.callerTurns >= 1
	}, 5*time.Second, 20*time.Millisecond)

	teamRuntime.mu.Lock()
	require.Equal(t, []string{teamSessionID}, teamRuntime.analyzeRuns,
		"resuming must reuse the dispatched instance instead of creating a new task")
	require.Equal(t, "analyze", teamRuntime.resumeCallID)
	require.Equal(t, "ckpt-1", teamRuntime.resumeCkptID)
	teamRuntime.mu.Unlock()

	require.Eventually(t, func() bool {
		current, statusErr := rt.RecoveryStatus(ctx, sessionID)
		return statusErr == nil && len(current.Interrupted) == 0
	}, 5*time.Second, 20*time.Millisecond)

	// The resumed Team's dispatcher owns its goroutine and keeps writing the
	// delivered event and the result message after the interrupted list clears;
	// let it finish before t.TempDir()'s RemoveAll runs, or the cleanup races
	// those writes and fails with "directory not empty" on Linux.
	waitForDispatchersDone(t, rt, sessionID)
	require.Eventually(t, func() bool {
		current, statusErr := rt.RecoveryStatus(ctx, sessionID)
		if statusErr != nil || current.Running {
			return false
		}
		for _, ev := range current.RecoveryHistory {
			if ev.Status == "completed" {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the recovery goroutine must finish writing before TempDir cleanup")
}

// A durable resume runs the Team's calls around the checkpoint, so a command
// that forbids replay still stops it. The retry must not be advertised as safe
// for such a Team, and an explicit retry must be refused up front instead of
// being accepted and dying on the policy error.
func TestRecoveryStatusWithdrawsRetryWhenDurableResumeStillReplaysCommand(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	sessions := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	transcripts := agent.NewFileTranscriptStore(files)

	defs := recoveryTestDefinitions()
	team := defs.Teams["analyze"]
	team.Calls = map[string]types.Call{
		"slot": {
			ID:      "slot",
			Type:    types.CallCommand,
			Command: &types.CommandSpec{Command: "prepare", ReplayPolicy: types.ReplayNever},
		},
	}
	defs.Teams["analyze"] = team

	rt := newTestRuntime(defs, &recoveryFakeTeamRuntime{}, sessions, nil)
	rt.SetTaskStore(tasks)
	rt.SetTranscriptStore(transcripts)

	sessionID := "fs-recover-blocked"
	seedMailboxSession(t, rt, sessionID, types.SessionIdle)
	teamSessionID := sessionID + ":analyze:1"
	dispatchedBy := &types.TeamSessionRef{
		TeamSessionID: sessionID + ":dev-lead",
		CallID:        "dev-lead",
		AgentTurnID:   "tt-parent:dev-lead",
	}
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionCreated,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID,
		},
		Payload: map[string]any{"team_session": types.TeamSession{
			ID:            teamSessionID,
			FlowSessionID: sessionID,
			TeamID:        "analyze",
			SessionSeq:    1,
			Lifecycle:     types.TeamLifecycleIsolated,
			TaskKey:       "task-1",
			DispatchedBy:  dispatchedBy,
			Status:        types.SessionRunning,
		}},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
		},
		Payload: map[string]any{"input": "do analysis"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentTurnStarted,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
			CallID:        "analyze",
			CallTurnID:    "tt-analyze:analyze",
			CallType:      types.CallAgent,
		},
		Payload: map[string]any{"input": "do analysis"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentTurnProgress,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft-analyze",
			TeamSessionID: teamSessionID,
			TeamTurnID:    "tt-analyze",
			TeamID:        "analyze",
			CallID:        "analyze",
			CallTurnID:    "tt-analyze:analyze",
			CallType:      types.CallAgent,
		},
		Payload: map[string]any{"checkpoint_id": "ckpt-1", "round": 2},
	}))
	require.NoError(t, tasks.Save(ctx, types.ToolTask{
		ID:            "task-run-1",
		FlowSessionID: sessionID,
		TeamID:        "dev-lead",
		CallID:        "dev-lead",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskFailed,
		Error:         "task was interrupted by process restart; explicit retry is required",
		Arguments: map[string]any{
			"flow_session_id": sessionID,
			"team_id":         "analyze",
			"caller_team":     "dev-lead",
			"call_id":         "dev-lead",
			"agent_turn_id":   "tt-parent:dev-lead",
			"task_key":        "task-1",
			"item":            "do analysis",
			"dispatched_at":   time.Now().UTC().Format(time.RFC3339Nano),
			"dispatched_by": map[string]any{
				"team_session_id": sessionID + ":dev-lead",
				"call_id":         "dev-lead",
				"agent_turn_id":   "tt-parent:dev-lead",
			},
		},
		CreatedAt: time.Now().UTC(),
	}))

	status, err := rt.RecoveryStatus(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, status.Interrupted, 1)
	require.False(t, status.Interrupted[0].SafeToRetry,
		"a durable resume that still runs an unreplayable command must not be offered as retryable")
	require.Contains(t, status.Interrupted[0].RetryReason, "slot")

	_, err = rt.Recover(ctx, sessionID, types.RecoveryRequest{
		Action:                types.RecoveryRetry,
		TargetTurnID:          status.Interrupted[0].TeamTurnID,
		AllowSideEffectReplay: true,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "slot")
}
