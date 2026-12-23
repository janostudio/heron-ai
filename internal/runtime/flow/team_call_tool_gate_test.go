package flow

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TestRunTeamAcceptsAnswerOnlyTeam is the counterweight to
// TestRunTeamRejectsIdleCallee.
//
// A Team whose agent declares no tools is finished when it answers: there is
// nothing else it could have done. Treating "no tool calls" as failure there
// makes every answer-only callee unusable — the caller is told the callee
// "did not do the work" after it already did, and retries until its rounds run
// out (minimal A→B fixture, 2026-10-27).
func TestRunTeamAcceptsAnswerOnlyTeam(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify-team"] = types.Team{
		ID: "verify-team",
		Calls: map[string]types.Call{
			"answer": {Type: types.CallAgent, AgentID: "answer-only"},
		},
	}
	defs.Agents = map[string]types.AgentConfig{
		"answer-only": {Name: "answer-only"},
	}

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-answer-only", types.SessionIdle)

	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
		TeamID:        "verify",
		Item:          "版本号是多少",
	})

	require.NoError(t, err)
	require.NotEqual(t, "failed", outcome.Status,
		"a team with no tools cannot fail for not using a tool")
}

// TestRunTeamStillRejectsIdleTeamWithTools keeps the s19 guard: a team that HAS
// tools and used none really did nothing.
func TestRunTeamStillRejectsIdleTeamWithTools(t *testing.T) {
	defs := testDefinitions()
	defs.Teams["verify-team"] = types.Team{
		ID: "verify-team",
		Calls: map[string]types.Call{
			"work": {Type: types.CallAgent, AgentID: "tool-agent"},
		},
	}
	defs.Agents = map[string]types.AgentConfig{
		"tool-agent": {Name: "tool-agent", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-idle-tools", types.SessionIdle)

	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
		TeamID:        "verify",
		Item:          "核实主分支",
	})

	require.NoError(t, err)
	require.Equal(t, "failed", outcome.Status, "a team with tools that used none did nothing")
	require.Contains(t, outcome.Error, "without calling any tool")
}

// countingToolTeamRuntime answers each Team turn with a fixed tool-call count
// and reply, so one test can drive a first round that works and a follow-up
// that answers from its context.
type countingToolTeamRuntime struct {
	mu        sync.Mutex
	toolCalls int
	reply     string
}

func (r *countingToolTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.mu.Lock()
	calls, reply := r.toolCalls, r.reply
	r.mu.Unlock()
	req.TeamTurn.StopReason = types.StopEndTurn
	result := types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: reply,
		Next:  &types.Route{Action: types.NextProceed},
	}
	if calls > 0 {
		result.CallResults = map[string]types.CallResult{
			"work": {Status: types.TurnCompleted, ToolCalls: calls},
		}
	}
	return result, nil
}

// TestRunTeamAcceptsAnswerOnlyContinuation: continuing a task whose earlier
// round already did the work may be answered from that context with no new
// tool call. A continuation that produced no reply at all is still caught.
func TestRunTeamAcceptsAnswerOnlyContinuation(t *testing.T) {
	defs := isolatedDefinitions()
	defs.Teams["dev-team"] = types.Team{
		ID:    "dev-team",
		Calls: map[string]types.Call{"work": {Type: types.CallAgent, AgentID: "worker"}},
	}
	defs.Agents = map[string]types.AgentConfig{
		"worker": {Name: "worker", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}
	recorder := &countingToolTeamRuntime{toolCalls: 1, reply: "first round done"}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-continue-answer", types.SessionIdle)
	spec := types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: session.ID + ":default"},
	}

	first, err := rt.RunTeam(context.Background(), spec)
	require.NoError(t, err)
	require.NotEqual(t, "failed", first.Status)

	recorder.mu.Lock()
	recorder.toolCalls = 0
	recorder.reply = "the answer was in round one"
	recorder.mu.Unlock()
	again, err := rt.RunTeam(context.Background(), spec)
	require.NoError(t, err)
	require.NotEqual(t, "failed", again.Status,
		"a continued task may answer from its earlier work without a new tool call")

	recorder.mu.Lock()
	recorder.reply = ""
	recorder.mu.Unlock()
	empty, err := rt.RunTeam(context.Background(), spec)
	require.NoError(t, err)
	require.Equal(t, "failed", empty.Status, "a continuation with nothing to say still did not do the work")
}
