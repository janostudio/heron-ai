package flow

import (
	"context"

	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TeamTurnCost is the cost of one TeamTurn, attributable to its task_key and
// its TeamTurnID. It folds fields that already exist on the turn and its
// result; nothing here is a limit or a gate.
type TeamTurnCost struct {
	TeamTurnID    string
	TeamSessionID string
	TeamID        string
	TaskKey       string
	DurationMS    int64
	ModelRounds   int
	ToolCalls     int
	TokensInput   int
	TokensOutput  int
}

// teamTurnCost derives one TeamTurn's cost from the turn, its session and its
// result. Model rounds are counted from the per-request stats of each call;
// tokens come from the TeamTurnResult.Usage aggregate (the sum of the calls'
// usage, never added to the call layer as well).
func teamTurnCost(teamTurn types.TeamTurn, taskKey string, result types.TeamTurnResult) TeamTurnCost {
	cost := TeamTurnCost{
		TeamTurnID:    teamTurn.ID,
		TeamSessionID: teamTurn.TeamSessionID,
		TeamID:        teamTurn.TeamID,
		TaskKey:       taskKey,
		ToolCalls:     totalToolCalls(result),
		TokensInput:   result.Usage.PromptTokens,
		TokensOutput:  result.Usage.CompletionTokens,
	}
	for _, call := range result.CallResults {
		cost.ModelRounds += len(call.Requests)
	}
	if teamTurn.FinishedAt != nil && !teamTurn.StartedAt.IsZero() {
		cost.DurationMS = teamTurn.FinishedAt.Sub(teamTurn.StartedAt).Milliseconds()
	}
	if cost.DurationMS < 0 {
		cost.DurationMS = 0
	}
	return cost
}

// recordTeamTurnCost folds one TeamTurn's cost into the process metrics. It only
// observes: no limit or scheduler decision reads these counters.
func recordTeamTurnCost(cost TeamTurnCost) {
	metrics.Add(metricTeamTurnDurationMS, cost.DurationMS)
	metrics.Add(metricModelRounds, int64(cost.ModelRounds))
	metrics.Add(metricToolCalls, int64(cost.ToolCalls))
	metrics.Add(metricTokensInput, int64(cost.TokensInput))
	metrics.Add(metricTokensOutput, int64(cost.TokensOutput))
}

// teamTurnCostPayload is the JSON shape folded into the session.team_turn.ended
// payload so a reader of the event stream can aggregate by task_key without
// re-deriving from team_result.
func teamTurnCostPayload(cost TeamTurnCost) map[string]any {
	return map[string]any{
		"task_key":      cost.TaskKey,
		"duration_ms":   cost.DurationMS,
		"model_rounds":  cost.ModelRounds,
		"tool_calls":    cost.ToolCalls,
		"tokens_input":  cost.TokensInput,
		"tokens_output": cost.TokensOutput,
	}
}

// AggregateTeamTurnCosts sums the per-TeamTurn cost payload of a session's
// session.team_turn.ended events, keyed by task_key. A TeamTurn without a
// task_key is keyed by its TeamTurnID so every turn stays attributable.
func AggregateTeamTurnCosts(events []storage.SessionEvent) map[string]TeamTurnCost {
	out := make(map[string]TeamTurnCost)
	for _, event := range events {
		if event.Type != types.EventTeamTurnEnded || event.Payload == nil {
			continue
		}
		raw, ok := event.Payload["cost"].(map[string]any)
		if !ok {
			continue
		}
		key := payloadString(raw, "task_key")
		if key == "" {
			key = event.TeamTurnID
		}
		total := out[key]
		total.TaskKey = key
		total.DurationMS += int64(payloadNumber(raw, "duration_ms"))
		total.ModelRounds += int(payloadNumber(raw, "model_rounds"))
		total.ToolCalls += int(payloadNumber(raw, "tool_calls"))
		total.TokensInput += int(payloadNumber(raw, "tokens_input"))
		total.TokensOutput += int(payloadNumber(raw, "tokens_output"))
		out[key] = total
	}
	return out
}

// SessionTeamTurnCosts reads the session's flow events and returns its cost
// aggregation by task_key.
func (r *Runtime) SessionTeamTurnCosts(ctx context.Context, sessionID string) (map[string]TeamTurnCost, error) {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return AggregateTeamTurnCosts(events), nil
}

// payloadNumber reads a JSON number from a payload that may hold an int, an
// int64 or a float64 (the shape a JSONL round-trip produces).
func payloadNumber(payload map[string]any, key string) float64 {
	if payload == nil {
		return 0
	}
	switch value := payload[key].(type) {
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case float64:
		return value
	default:
		return 0
	}
}
