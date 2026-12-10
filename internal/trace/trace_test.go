package trace

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A turn with one team, one agent, two model rounds and two tool calls (one of
// them failed) — the shape every real session has, at the smallest size that
// still exercises the nesting.
func turnEvents() []storage.SessionEvent {
	base := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) time.Time { return base.Add(offset) }
	header := func(kind string, offset time.Duration) types.EventHeader {
		return types.EventHeader{
			Type:          kind,
			FlowSessionID: "fs_test_session",
			FlowTurnID:    "ft_test_turn",
			TeamTurnID:    "tt_test_team",
			TeamID:        "desk",
			CallID:        "answer",
			CallTurnID:    "ct_test_call",
			CreatedAt:     at(offset),
		}
	}
	teamTurn := types.TeamTurn{ID: "tt_test_team", TeamID: "desk", StartedAt: at(10 * time.Millisecond)}
	finished := at(900 * time.Millisecond)
	teamTurn.FinishedAt = &finished

	return []storage.SessionEvent{
		{EventHeader: header(types.EventFlowTurnStarted, 0), Payload: map[string]any{
			"turn": types.FlowTurn{ID: "ft_test_turn"},
		}},
		{EventHeader: header(types.EventTeamTurnStarted, 10*time.Millisecond), Payload: map[string]any{
			"team_turn": teamTurn,
		}},
		{EventHeader: header(types.EventAgentTurnStarted, 20*time.Millisecond), Payload: map[string]any{
			"agent": "assistant",
		}},
		{EventHeader: header(types.EventAgentModelResponse, 320*time.Millisecond), Payload: map[string]any{
			"round":       0,
			"model":       "stub",
			"started_at":  at(20 * time.Millisecond),
			"duration_ms": 300,
			"usage":       types.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		}},
		{EventHeader: header(types.EventToolCallStarted, 330*time.Millisecond), Payload: map[string]any{
			"tool_name": "Read", "tool_call_id": "call_1", "round": 0,
		}},
		{EventHeader: header(types.EventToolCallCompleted, 380*time.Millisecond), Payload: map[string]any{
			"tool_name": "Read", "tool_call_id": "call_1", "round": 0,
		}},
		{EventHeader: header(types.EventAgentModelResponse, 700*time.Millisecond), Payload: map[string]any{
			"round":       1,
			"model":       "stub",
			"started_at":  at(390 * time.Millisecond),
			"duration_ms": 310,
			"usage":       types.TokenUsage{PromptTokens: 20, CompletionTokens: 8, TotalTokens: 28},
		}},
		{EventHeader: header(types.EventToolCallStarted, 710*time.Millisecond), Payload: map[string]any{
			"tool_name": "Bash", "tool_call_id": "call_2", "round": 1,
		}},
		{EventHeader: header(types.EventToolCallFailed, 750*time.Millisecond), Payload: map[string]any{
			"tool_name": "Bash", "tool_call_id": "call_2", "round": 1, "error": "exit status 1",
		}},
		{EventHeader: header(types.EventAgentTurnCompleted, 800*time.Millisecond), Payload: map[string]any{}},
		{EventHeader: header(types.EventTeamTurnEnded, 900*time.Millisecond), Payload: map[string]any{
			"team_result": types.TeamTurnResult{Turn: teamTurn, Next: &types.Route{Action: types.NextProceed}},
		}},
		{EventHeader: header(types.EventFlowTurnEnded, 950*time.Millisecond), Payload: map[string]any{
			"stop_reason": "end_turn", "awaiting": "user",
		}},
	}
}

// roundTrip re-encodes the events the way the JSONL replay delivers them, so the
// same assertions cover both shapes the package has to read.
func roundTrip(t *testing.T, events []storage.SessionEvent) []storage.SessionEvent {
	t.Helper()
	data, err := json.Marshal(events)
	require.NoError(t, err)
	var decoded []storage.SessionEvent
	require.NoError(t, json.Unmarshal(data, &decoded))
	return decoded
}

func spansByName(tr *Trace) map[string]*Span {
	out := make(map[string]*Span, len(tr.Spans))
	for _, span := range tr.Spans {
		out[span.Name] = span
	}
	return out
}

func TestBuildNestsEveryUnitOfWork(t *testing.T) {
	for _, events := range [][]storage.SessionEvent{turnEvents(), roundTrip(t, turnEvents())} {
		tr := Build("fs_test_session", events)
		byName := spansByName(tr)

		turn := byName["turn"]
		require.NotNil(t, turn)
		require.Equal(t, KindFlowTurn, turn.Kind)
		require.Equal(t, int64(950), turn.DurationMS)

		team := byName["team desk"]
		require.NotNil(t, team)
		require.Equal(t, turn.ID, team.ParentID, "a team turn belongs to its flow turn")
		require.Equal(t, int64(890), team.DurationMS)

		agent := byName["agent assistant"]
		require.NotNil(t, agent)
		require.Equal(t, team.ID, agent.ParentID)

		round0 := byName["model round 0"]
		require.NotNil(t, round0)
		require.Equal(t, agent.ID, round0.ParentID)
		require.Equal(t, int64(300), round0.DurationMS, "the round's own duration is what the event recorded")
		require.Equal(t, TimingMeasured, round0.Timing)

		read := byName["tool Read"]
		require.NotNil(t, read)
		require.Equal(t, agent.ID, read.ParentID)
		require.Equal(t, int64(50), read.DurationMS)
		require.Equal(t, StatusOK, read.Status)

		bash := byName["tool Bash"]
		require.NotNil(t, bash)
		require.Equal(t, StatusFailed, bash.Status)
		require.Equal(t, "exit status 1", bash.Detail["error"])
	}
}

// The totals are the answer the tree exists for: model time, tool time, and what
// the engine itself spent.
func TestBuildTotalsSumTheThreeBuckets(t *testing.T) {
	tr := Build("fs_test_session", roundTrip(t, turnEvents()))

	require.Equal(t, int64(950), tr.Totals.WallMS)
	require.Equal(t, int64(610), tr.Totals.ModelMS)
	require.Equal(t, int64(90), tr.Totals.ToolMS)
	require.Equal(t, int64(250), tr.Totals.OrchestrationMS)
	require.Equal(t, 2, tr.Totals.ModelCalls)
	require.Equal(t, 2, tr.Totals.ToolCalls)
	require.Equal(t, 1, tr.Totals.FailedTools)
}

// A record written before model rounds carried timing, or one whose round never
// answered, still produces a row — marked unmeasured instead of a false zero.
func TestBuildMarksUnmeasurableSpans(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{
				Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_1",
				CreatedAt: time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC),
			},
			Payload: map[string]any{"turn": map[string]any{"id": "ft_1"}},
		},
		{
			EventHeader: types.EventHeader{
				Type: types.EventAgentModelResponse, FlowSessionID: "fs_test_session", FlowTurnID: "ft_1",
				CallTurnID: "ct_1", CreatedAt: time.Date(2026, 3, 4, 10, 0, 2, 0, time.UTC),
			},
			Payload: map[string]any{"round": float64(0), "model": "stub"},
		},
	}

	tr := Build("fs_test_session", events)
	byName := spansByName(tr)
	round := byName["model round 0"]
	require.NotNil(t, round)
	require.Equal(t, TimingUnknown, round.Timing)
	require.Zero(t, round.DurationMS)
	require.Equal(t, 1, tr.Totals.ModelCalls, "an unmeasured call is still a call")
	require.Zero(t, tr.Totals.ModelMS)
}

// Parallel tool calls overlap, so model+tool time can exceed the wall clock. The
// remainder must read as "overlapped", never as a negative number.
func TestBuildDoesNotProduceNegativeOrchestration(t *testing.T) {
	base := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_1", CreatedAt: base},
			Payload:     map[string]any{"turn": map[string]any{"id": "ft_1"}},
		},
		{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_1", CreatedAt: base.Add(100 * time.Millisecond)},
			Payload:     map[string]any{"stop_reason": "end_turn"},
		},
		{
			EventHeader: types.EventHeader{Type: types.EventToolCallStarted, FlowTurnID: "ft_1", CallTurnID: "ct_1", CreatedAt: base},
			Payload:     map[string]any{"tool_name": "Read", "tool_call_id": "a"},
		},
		{
			EventHeader: types.EventHeader{Type: types.EventToolCallCompleted, FlowTurnID: "ft_1", CallTurnID: "ct_1", CreatedAt: base.Add(200 * time.Millisecond)},
			Payload:     map[string]any{"tool_name": "Read", "tool_call_id": "a"},
		},
	}

	tr := Build("fs_test_session", events)

	require.Equal(t, int64(100), tr.Totals.WallMS)
	require.Equal(t, int64(200), tr.Totals.ToolMS)
	require.Zero(t, tr.Totals.OrchestrationMS, "overlap is not a negative remainder")
}

// A turn still running has no end; the row must exist and say so, because the
// question "what is it doing right now" is asked mid-flight.
func TestBuildKeepsRunningTurn(t *testing.T) {
	events := []storage.SessionEvent{{
		EventHeader: types.EventHeader{
			Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_1",
			CreatedAt: time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC),
		},
		Payload: map[string]any{"turn": map[string]any{"id": "ft_1"}},
	}}

	tr := Build("fs_test_session", events)

	require.Len(t, tr.Spans, 1)
	require.Equal(t, StatusRunning, tr.Spans[0].Status)
	require.Zero(t, tr.Spans[0].DurationMS)
}

// An empty session is an empty trace, not an error.
func TestBuildEmpty(t *testing.T) {
	tr := Build("fs_test_session", nil)

	require.Empty(t, tr.Spans)
	require.Zero(t, tr.Totals.WallMS)
}
