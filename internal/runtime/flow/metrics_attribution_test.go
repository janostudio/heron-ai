package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A dispatch that has to wait for a Team instance slot records the wait and its
// count; an uncontended acquisition records neither.
func TestTeamSlotWaitCountsOnlyContendedAcquisitions(t *testing.T) {
	metrics.Reset()
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	require.NoError(t, rt.acquireTeamSlot(ctx, session.ID, "dev", 7))
	rt.clearTeamBusySeq(session.ID, "dev", 7)
	require.Zero(t, metrics.Value("team_slot_wait_count_total"),
		"an uncontended acquisition must not count as a wait")

	// Hold the slot, then acquire it from another goroutine: the second
	// acquisition polls until the first releases it.
	require.True(t, rt.tryMarkTeamBusySeq(session.ID, "dev", 7))
	done := make(chan error, 1)
	go func() {
		done <- rt.acquireTeamSlot(ctx, session.ID, "dev", 7)
	}()
	time.Sleep(3 * teamSlotPollInterval)
	rt.clearTeamBusySeq(session.ID, "dev", 7)
	require.NoError(t, <-done)

	require.Equal(t, int64(1), metrics.Value("team_slot_wait_count_total"))
	require.GreaterOrEqual(t, metrics.Value("team_slot_wait_ms_total"), int64(1))
	rendered := metrics.Render()
	require.Contains(t, rendered, "# TYPE heron_team_slot_wait_ms_total counter\n")
	require.Contains(t, rendered, "# TYPE heron_team_slot_wait_count_total counter\n")
}

// A dispatch refused at the active-instance ceiling increments the rejection
// counter and still fails with the same error.
func TestTaskSessionRejectedCounterIncrementsAtCeiling(t *testing.T) {
	metrics.Reset()
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{MaxActiveTeamSessions: 1})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)
	require.Zero(t, metrics.Value("task_session_rejected_total"))

	second := dispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "failed", second.Status)
	require.Contains(t, second.Error, "limit 1")
	require.Equal(t, int64(1), metrics.Value("task_session_rejected_total"))
	require.Contains(t, metrics.Render(), "heron_task_session_rejected_total 1\n")
}

// One TeamTurn's cost is folded into the process metrics and into the ending
// event's cost payload, and the session events aggregate by task_key.
type costFakeTeamRuntime struct{}

func (f *costFakeTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	req.TeamTurn.StopReason = types.StopEndTurn
	usage := types.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}
	return types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: "done",
		CallResults: map[string]types.CallResult{
			"call-1": {
				Requests:  []types.ModelRequestStats{{Round: 1}, {Round: 2}},
				ToolCalls: 3,
				Usage:     usage,
			},
		},
		Usage: usage,
		Next:  &types.Route{Action: types.NextProceed},
	}, nil
}

func TestTeamTurnCostIsRecordedAndAggregatedByTaskKey(t *testing.T) {
	metrics.Reset()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(isolatedDefinitions(), &costFakeTeamRuntime{}, writer, nil)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)
	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)
	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoB-207", "fs:default").Status)

	require.Equal(t, int64(6), metrics.Value("model_rounds_total"),
		"three TeamTurns × two model rounds each")
	require.Equal(t, int64(9), metrics.Value("tool_calls_total"))
	require.Equal(t, int64(300), metrics.Value("tokens_input_total"))
	require.Equal(t, int64(60), metrics.Value("tokens_output_total"))
	require.GreaterOrEqual(t, metrics.Value("team_turn_duration_ms_total"), int64(0))
	rendered := metrics.Render()
	for _, name := range []string{
		"heron_team_turn_duration_ms_total",
		"heron_model_rounds_total",
		"heron_tool_calls_total",
		"heron_tokens_input_total",
		"heron_tokens_output_total",
	} {
		require.Contains(t, rendered, name)
	}

	// The ending event carries the cost payload, and the reader folds it by
	// task_key: repoA-143 ran twice, repoB-207 once.
	events, err := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, err)
	var ended []storage.SessionEvent
	for _, event := range events {
		if event.Type == types.EventTeamTurnEnded {
			ended = append(ended, event)
		}
	}
	require.Len(t, ended, 3)
	for _, event := range ended {
		cost, ok := event.Payload["cost"].(map[string]any)
		require.True(t, ok, "session.team_turn.ended must carry a cost payload")
		require.NotEmpty(t, cost["task_key"])
		require.Equal(t, float64(2), cost["model_rounds"])
		require.Equal(t, float64(3), cost["tool_calls"])
		require.Equal(t, float64(100), cost["tokens_input"])
		require.Equal(t, float64(20), cost["tokens_output"])
	}

	byTask, err := rt.SessionTeamTurnCosts(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, byTask, 2)
	require.Equal(t, 4, byTask["repoA-143"].ModelRounds)
	require.Equal(t, 6, byTask["repoA-143"].ToolCalls)
	require.Equal(t, 200, byTask["repoA-143"].TokensInput)
	require.Equal(t, 40, byTask["repoA-143"].TokensOutput)
	require.Equal(t, 2, byTask["repoB-207"].ModelRounds)
	require.Equal(t, 3, byTask["repoB-207"].ToolCalls)
	require.Equal(t, 100, byTask["repoB-207"].TokensInput)
	require.Equal(t, 20, byTask["repoB-207"].TokensOutput)
}

// A TeamTurn without a task_key (a shared Team) is still attributable: the
// aggregate keys it by its TeamTurnID.
func TestAggregateTeamTurnCostsFallsBackToTeamTurnID(t *testing.T) {
	events := []storage.SessionEvent{{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, TeamTurnID: "tt-shared"},
		Payload: map[string]any{"cost": map[string]any{
			"task_key": "", "duration_ms": 12, "model_rounds": 1, "tool_calls": 2,
			"tokens_input": 8, "tokens_output": 4,
		}},
	}}
	byTask := AggregateTeamTurnCosts(events)
	require.Len(t, byTask, 1)
	cost := byTask["tt-shared"]
	require.Equal(t, int64(12), cost.DurationMS)
	require.Equal(t, 1, cost.ModelRounds)
	require.Equal(t, 2, cost.ToolCalls)
	require.Equal(t, 8, cost.TokensInput)
	require.Equal(t, 4, cost.TokensOutput)
	require.True(t, strings.HasPrefix(cost.TaskKey, "tt-shared"))
}
