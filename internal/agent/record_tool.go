package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/trace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// RecordToolName is the model-facing name of the read-only session-record tool.
const RecordToolName = "Record"

// RecordTool reports what actually happened in the session the caller belongs
// to: the three-layer event timeline, the terminal fields of each turn, and the
// Flow-scope records that were published.
//
// It exists because the events are outside the file tools' reach on purpose —
// a transcript holds raw model output and, for a directory, other sessions'
// output too. A tool that answers "what did my own session do" is the supported
// way to ask; naming a different session is not.
type RecordTool struct {
	source eval.FactSource
}

// NewRecordTool builds the tool over the same fact source the HTTP record
// endpoint reads, so the two cannot disagree about what a session contains.
func NewRecordTool(source eval.FactSource) *RecordTool {
	return &RecordTool{source: source}
}

func (t *RecordTool) Name() string { return RecordToolName }

func (t *RecordTool) Description() string {
	return "Read what already happened in this conversation: the ordered event timeline " +
		"(turn start/end, team turns with their next action, agent turns, tool calls) and the " +
		"Flow-scope records that were published. Use it to answer \"why did the last turn stop " +
		"where it did\" before changing any configuration. For the session the caller is part of " +
		"it returns the timeline; for another session id it returns only each turn's terminal " +
		"facts, so a thread found in the logs can be followed without reading that session's " +
		"raw output. Pass record=<name> to return one flow record in full: the copy rendered " +
		"into the conversation truncates long Data fields, this one does not."
}

func (t *RecordTool) NeedsApproval() bool { return false }

func (t *RecordTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

func (t *RecordTool) Parameters() map[string]any {
	return map[string]any{
		"layer": map[string]any{
			"type": "string",
			"enum": []string{"all", "flow", "team", "agent", "trace"},
			"description": "Which layer to report. flow = turn and team-turn events (where the work went); " +
				"team = agent turns and command turns (who ran); agent = model responses and tool calls " +
				"(what was tried); trace = the same events paired into spans with durations, which is how " +
				"you answer where the time went; all = every layer. Default all.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "How many of the most recent events to return. Default 40, maximum 200.",
		},
		"session_id": map[string]any{
			"type":        "string",
			"description": "Optional. The current session returns its timeline. Another session id returns only its turns' terminal facts (turn_id, input, stop_reason, awaiting, reply) — enough to follow an id found with Logs(scope=all); its event timeline stays out of reach.",
		},
		"record": map[string]any{
			"type":        "string",
			"description": "Optional. Return this flow record's full Data instead of the event timeline (e.g. AnalysisReport). The copy rendered into the conversation truncates Data; this one does not.",
		},
		"revision": map[string]any{
			"type":        "integer",
			"description": "Optional, with record: pick this revision instead of the latest one.",
		},
	}
}

func (t *RecordTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.source == nil {
		return &types.ToolResult{Success: false, Error: "record tool is not configured"}, nil
	}
	scope, ok := types.ToolScopeFromContext(ctx)
	if !ok || strings.TrimSpace(scope.FlowSessionID) == "" {
		return &types.ToolResult{Success: false, Error: "record tool is only available inside an Agent execution context"}, nil
	}
	if name := strings.TrimSpace(stringParam(params, "record")); name != "" {
		return t.recordByName(ctx, scope.FlowSessionID, name, numberParam(params, "revision")), nil
	}
	limit := numberParam(params, "limit")
	if limit <= 0 {
		limit = 40
	}
	if limit > 200 {
		limit = 200
	}
	if asked := strings.TrimSpace(stringParam(params, "session_id")); asked != "" && asked != scope.FlowSessionID {
		// Another session reads at its terminal boundary only: the outcomes of
		// its turns, not the timeline behind them. That is enough to follow an
		// id found with Logs(scope=all) instead of stopping at a wall, and it
		// keeps the guarantee — the events carry raw model output and tool
		// results, which is why they are not reachable from another session.
		return t.crossSessionSummary(ctx, asked, limit), nil
	}
	layer := strings.TrimSpace(stringParam(params, "layer"))
	if layer == "" {
		layer = "all"
	}

	observer := eval.NewObserver(t.source)
	facts, err := observer.Observe(ctx, scope.FlowSessionID)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}

	if layer == "trace" {
		return traceResult(scope.FlowSessionID, facts.Events)
	}

	events := make([]map[string]any, 0, limit)
	for _, event := range facts.Events {
		if !layerMatches(layer, event.Type) {
			continue
		}
		events = append(events, eventView(event))
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}

	records := make([]map[string]any, 0, len(facts.Evidence))
	for _, record := range facts.Evidence {
		records = append(records, map[string]any{
			"name":     record.Name,
			"scope":    record.Scope,
			"summary":  record.Summary,
			"data":     record.Data,
			"producer": record.Producer,
		})
	}

	out := map[string]any{
		"session_id":   scope.FlowSessionID,
		"layer":        layer,
		"event_count":  len(facts.Events),
		"events":       events,
		"records":      records,
		"events_shown": len(events),
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

// recordByName returns one flow record in full: the copy rendered into the
// conversation flattens and truncates Data, and the revision lets a reader see
// superseded versions instead of guessing which one the prompt quoted.
func (t *RecordTool) recordByName(ctx context.Context, sessionID, name string, revision int) *types.ToolResult {
	records, err := t.source.Records(ctx, sessionID)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}
	}
	names := make([]string, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	var match *types.SharedRecord
	for i := range records {
		record := &records[i]
		if record.Name != "" {
			if _, ok := seen[record.Name]; !ok {
				seen[record.Name] = struct{}{}
				names = append(names, record.Name)
			}
		}
		if record.Name != name {
			continue
		}
		if revision > 0 && record.Revision != revision {
			continue
		}
		if match == nil || record.Revision >= match.Revision {
			match = record
		}
	}
	if match == nil {
		sort.Strings(names)
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("record %q (revision %d) not found; available records: %s", name, revision, strings.Join(names, ", ")),
		}
	}
	out := map[string]any{
		"name":       match.Name,
		"kind":       match.Kind,
		"scope":      match.Scope,
		"revision":   match.Revision,
		"status":     match.Status,
		"summary":    match.Summary,
		"data":       match.Data,
		"basis":      match.Basis,
		"producer":   match.Producer,
		"created_at": match.CreatedAt,
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}
	}
	return &types.ToolResult{Success: true, Content: string(data)}
}

// traceResult reports the session as spans instead of as a flat event list: the
// same record, paired into units of work with a parent and a duration.
func traceResult(sessionID string, events []storage.SessionEvent) (*types.ToolResult, error) {
	built := trace.Build(sessionID, events)
	data, err := json.MarshalIndent(built, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

func layerMatches(layer, eventType string) bool {
	switch layer {
	case "flow":
		return strings.HasPrefix(eventType, "session.turn.") || strings.HasPrefix(eventType, "session.team_turn.")
	case "team":
		return strings.HasPrefix(eventType, "session.agent_turn.") || strings.HasPrefix(eventType, "session.command_turn.")
	case "agent":
		return strings.HasPrefix(eventType, "session.agent.") || strings.HasPrefix(eventType, "session.tool_call.")
	case "all":
		return true
	default:
		return true
	}
}

// eventView keeps the fields that explain a routing decision and drops the rest:
// a full payload carries prompts and tool output, which is both too large for a
// tool result and not what the question is about.
func eventView(event storage.SessionEvent) map[string]any {
	view := map[string]any{
		"seq":  event.Seq,
		"type": event.Type,
		"at":   event.CreatedAt,
	}
	if event.TeamID != "" {
		view["team"] = event.TeamID
	}
	if event.CallID != "" {
		view["call"] = event.CallID
	}
	if event.FlowTurnID != "" {
		view["flow_turn"] = event.FlowTurnID
	}
	for _, key := range []string{"stop_reason", "awaiting", "next", "error", "tool_name", "records"} {
		if value, ok := event.Payload[key]; ok {
			view[key] = value
		}
	}
	if teamResult, ok := event.Payload["team_result"].(map[string]any); ok {
		if turn, ok := teamResult["turn"].(map[string]any); ok {
			next, _ := turn["next"].(map[string]any)
			view["next_action"] = next["action"]
		}
	}
	return view
}

// numberParam reads an integer parameter that the model may have written as a
// JSON number or as a numeric string; anything else counts as absent.
func numberParam(params map[string]any, name string) int {
	switch value := params[name].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &parsed); err == nil {
			return parsed
		}
	}
	return 0
}

// crossSessionSummary answers "how did that session end" for a session the
// caller does not belong to.
//
// The timeline stays out of reach: it carries raw model output and tool
// results, and another session's output is exactly what the isolation keeps
// apart. The terminal facts of its turns are a different thing — a reader that
// already has the id from Logs(scope=all) is asking "where did this stop", and
// answering that is what turns two disconnected tools into one path.
func (t *RecordTool) crossSessionSummary(ctx context.Context, sessionID string, limit int) *types.ToolResult {
	observer := eval.NewObserver(t.source)
	facts, err := observer.Observe(ctx, sessionID)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}
	}
	turns := facts.FlowTurns
	if limit > 0 && len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	replies := repliesByTurn(facts.Events)
	out := make([]map[string]any, 0, len(turns))
	for _, turn := range turns {
		item := map[string]any{
			"turn_id":     turn.FlowTurnID,
			"input":       turn.Input,
			"origin":      turn.Origin,
			"stop_reason": string(turn.StopReason),
			"awaiting":    string(turn.Awaiting),
		}
		if turn.Next != nil {
			item["next"] = turn.Next
		}
		if reply, ok := replies[turn.FlowTurnID]; ok {
			item["reply"] = reply
		}
		if len(turn.Teams) > 0 {
			item["teams"] = turn.Teams
		}
		if !turn.StartedAt.IsZero() {
			item["started_at"] = turn.StartedAt.UTC().Format(time.RFC3339)
		}
		if !turn.FinishedAt.IsZero() {
			item["finished_at"] = turn.FinishedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	payload := map[string]any{
		"session_id": sessionID,
		"scope":      "terminal facts of another session; its event timeline is not readable from here",
		"turns":      out,
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}
	}
	return &types.ToolResult{Success: true, Content: string(body)}
}

// repliesByTurn pairs a flow turn with the reply its terminal event carries.
// The reply is not part of the derived facts, and it is the field a reader
// follows a thread by.
func repliesByTurn(events []storage.SessionEvent) map[string]string {
	out := make(map[string]string)
	for _, event := range events {
		if event.Payload == nil || strings.TrimSpace(event.FlowTurnID) == "" {
			continue
		}
		reply, _ := event.Payload["reply"].(string)
		if strings.TrimSpace(reply) == "" {
			continue
		}
		out[event.FlowTurnID] = reply
	}
	return out
}
