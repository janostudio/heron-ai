package evalrun

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Observation folds the three session log layers (flow/team/agent) into the
// fields the checks read. It mirrors the shape a run writes to
// observation.json.
type ToolCall struct {
	ToolCallID   string
	Name         string
	Arguments    map[string]any
	Round        int
	Ok           *bool
	Error        string
	ErrorClass   string
	ExitCode     *int
	Content      string
	ScriptCallID string
	ScriptStep   *int
}

type ModelResponse struct {
	Round        int
	FinishReason string
	Text         string
	ToolCalls    []any
	Usage        map[string]any
	DurationMS   int
}

type MailboxEvent struct {
	Type      string
	MessageID string
	ToTeam    string
	Kind      string
	Seq       int64
}

type TeamTurnSpan struct {
	TeamID     string
	TeamTurnID string
	StartSeq   int64
	EndSeq     *int64
}

type TurnStart struct {
	Seq    int64
	Origin string
}

type Observation struct {
	SessionID          string
	Events             []map[string]any
	ToolCalls          []*ToolCall
	ModelResponses     []ModelResponse
	Usage              map[string]any
	StopReason         string
	Awaiting           string
	Origin             string
	Error              string
	Reply              string
	Status             string
	UserInput          string
	Records            []string
	RecordsConsumed    []string
	TurnOrigins        []string
	TurnStarts         []TurnStart
	TeamTurnSpans      []*TeamTurnSpan
	TeamTurnOverlaps   []string
	MailboxEvents      []MailboxEvent
	Compactions        int
	CompactionSummarys []string
	TeamTurns          []string
}

func (o *Observation) topLevelCalls() []*ToolCall {
	var out []*ToolCall
	for _, call := range o.ToolCalls {
		if call.ScriptCallID == "" {
			out = append(out, call)
		}
	}
	return out
}

func (o *Observation) scriptSteps() []*ToolCall {
	var out []*ToolCall
	for _, call := range o.ToolCalls {
		if call.ScriptCallID != "" {
			out = append(out, call)
		}
	}
	return out
}

// failedCalls drops the duplicate outer REPL failure when an inner script step
// already failed with the same error.
func (o *Observation) failedCalls() []*ToolCall {
	var failed []*ToolCall
	for _, call := range o.ToolCalls {
		if call.Ok != nil && !*call.Ok {
			failed = append(failed, call)
		}
	}
	hasStepFailure := false
	for _, call := range failed {
		if call.ScriptCallID != "" {
			hasStepFailure = true
			break
		}
	}
	if !hasStepFailure {
		return failed
	}
	out := make([]*ToolCall, 0, len(failed))
	for _, call := range failed {
		if call.ScriptCallID != "" {
			out = append(out, call)
			continue
		}
		if strings.EqualFold(call.Name, "REPL") &&
			(strings.Contains(call.Error, "ToolCallError") || strings.Contains(call.Error, "script error")) {
			continue
		}
		out = append(out, call)
	}
	return out
}

func (o *Observation) failureClasses() map[string]int {
	counts := map[string]int{}
	for _, call := range o.failedCalls() {
		key := call.ErrorClass
		if key == "" {
			key = "unknown"
		}
		counts[key]++
	}
	return counts
}

func asMap(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

func asString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func asInt(value any) int {
	switch number := value.(type) {
	case float64:
		return int(number)
	case int:
		return number
	case int64:
		return int(number)
	}
	return 0
}

func addUsage(total map[string]any, usage map[string]any) {
	for key, value := range usage {
		switch number := value.(type) {
		case float64:
			total[key] = asIntFloat(total[key]) + number
		case int:
			total[key] = asIntFloat(total[key]) + float64(number)
		}
	}
}

func asIntFloat(value any) float64 {
	switch number := value.(type) {
	case float64:
		return number
	case int:
		return float64(number)
	}
	return 0
}

type rawEvent struct {
	Seq           int64          `json:"seq"`
	Type          string         `json:"type"`
	FlowSessionID string         `json:"flow_session_id"`
	TeamID        string         `json:"team_id"`
	TeamTurnID    string         `json:"team_turn_id"`
	Payload       map[string]any `json:"payload"`
}

// observeSession reads the three layer files under sessionDir and folds them
// into one Observation ordered by the globally monotonic seq.
func observeSession(sessionDir string) (*Observation, error) {
	var events []*rawEvent
	for _, layer := range []string{"flow", "team", "agent"} {
		path := filepath.Join(sessionDir, layer+".jsonl")
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var event rawEvent
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				continue
			}
			events = append(events, &event)
		}
		_ = file.Close()
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })

	obs := &Observation{Usage: map[string]any{}}
	calls := map[string]*ToolCall{}
	var order []string
	activeTeamTurns := map[string]string{}
	teamSpans := map[string]*TeamTurnSpan{}

	callFor := func(callID, name, scriptCallID string, scriptStep *int) *ToolCall {
		if call, ok := calls[callID]; ok {
			if call.Name == "" {
				call.Name = name
			}
			return call
		}
		call := &ToolCall{
			ToolCallID:   callID,
			Name:         name,
			Arguments:    map[string]any{},
			ScriptCallID: scriptCallID,
			ScriptStep:   scriptStep,
		}
		calls[callID] = call
		order = append(order, callID)
		return call
	}

	for _, event := range events {
		etype := event.Type
		payload := event.Payload
		if payload == nil {
			payload = map[string]any{}
		}
		if obs.SessionID == "" {
			obs.SessionID = event.FlowSessionID
		}
		switch {
		case etype == "session.turn.started":
			turn := asMap(payload["turn"])
			origin := asString(turn["origin"])
			if origin == "" {
				origin = asString(payload["origin"])
			}
			if origin != "" {
				obs.Origin = origin
				obs.TurnOrigins = append(obs.TurnOrigins, origin)
				obs.TurnStarts = append(obs.TurnStarts, TurnStart{Seq: event.Seq, Origin: origin})
			}
			input := asString(payload["input"])
			if input == "" {
				input = asString(turn["input"])
			}
			if input != "" {
				obs.UserInput = input
			}
		case etype == "session.turn.ended":
			obs.StopReason = asString(payload["stop_reason"])
			obs.Awaiting = asString(payload["awaiting"])
			obs.Error = asString(payload["error"])
			obs.Reply = asString(payload["reply"])
			if origin := asString(payload["origin"]); origin != "" {
				obs.Origin = origin
			}
			if session := asMap(payload["session"]); session != nil {
				if status := asString(session["status"]); status != "" {
					obs.Status = status
				}
			}
		case etype == "session.record.published":
			if record := asMap(payload["record"]); record != nil {
				if name := asString(record["name"]); name != "" {
					obs.Records = append(obs.Records, name)
				}
			}
		case etype == "session.record.consumed":
			if record := asMap(payload["record"]); record != nil {
				if name := asString(record["name"]); name != "" {
					obs.RecordsConsumed = append(obs.RecordsConsumed, name)
				}
			}
		case strings.HasPrefix(etype, "session.mailbox.message."):
			msg := asMap(payload["message"])
			to := map[string]any{}
			if msg != nil {
				to = asMap(msg["to"])
			}
			if to == nil {
				to = map[string]any{}
			}
			toTeam := asString(to["team_id"])
			if toTeam == "" {
				toTeam = event.TeamID
			}
			event := MailboxEvent{Type: etype, ToTeam: toTeam, Seq: event.Seq}
			if msg != nil {
				event.MessageID = asString(msg["message_id"])
				event.Kind = asString(msg["kind"])
			}
			obs.MailboxEvents = append(obs.MailboxEvents, event)
		case etype == "session.context.compacted":
			obs.Compactions++
			obs.CompactionSummarys = append(obs.CompactionSummarys, asString(payload["summary"]))
		case etype == "session.team_turn.started":
			teamID := event.TeamID
			turnID := event.TeamTurnID
			if teamID != "" {
				obs.TeamTurns = append(obs.TeamTurns, teamID)
				if previous, active := activeTeamTurns[teamID]; active {
					label := turnID
					if label == "" {
						label = "?"
					}
					obs.TeamTurnOverlaps = append(obs.TeamTurnOverlaps,
						teamID+": overlapping turns "+previous+" and "+label)
				}
				label := turnID
				if label == "" {
					label = "?"
				}
				activeTeamTurns[teamID] = label
				span := &TeamTurnSpan{TeamID: teamID, TeamTurnID: turnID, StartSeq: event.Seq}
				obs.TeamTurnSpans = append(obs.TeamTurnSpans, span)
				if turnID != "" {
					teamSpans[turnID] = span
				}
			}
		case etype == "session.team_turn.ended":
			if span, ok := teamSpans[event.TeamTurnID]; ok {
				end := event.Seq
				span.EndSeq = &end
			}
			delete(activeTeamTurns, event.TeamID)
		case etype == "session.agent.model_response":
			toolCalls, _ := payload["tool_calls"].([]any)
			response := ModelResponse{
				Round:        asInt(payload["round"]),
				FinishReason: asString(payload["finish_reason"]),
				Text:         asString(payload["text"]),
				ToolCalls:    toolCalls,
				Usage:        asMap(payload["usage"]),
				DurationMS:   asInt(payload["duration_ms"]),
			}
			obs.ModelResponses = append(obs.ModelResponses, response)
			addUsage(obs.Usage, response.Usage)
		case etype == "session.tool_call.started":
			callID := asString(payload["tool_call_id"])
			scriptCallID := asString(payload["script_call_id"])
			var scriptStep *int
			if raw, ok := payload["script_step"]; ok && raw != nil {
				number := asInt(raw)
				scriptStep = &number
			}
			call := callFor(callID, asString(payload["tool_name"]), scriptCallID, scriptStep)
			call.Arguments = asMap(payload["arguments"])
			if call.Arguments == nil {
				call.Arguments = map[string]any{}
			}
			call.Round = asInt(payload["round"])
		case etype == "session.tool_call.completed" || etype == "session.tool_call.failed":
			callID := asString(payload["tool_call_id"])
			scriptCallID := asString(payload["script_call_id"])
			var scriptStep *int
			if raw, ok := payload["script_step"]; ok && raw != nil {
				number := asInt(raw)
				scriptStep = &number
			}
			call := callFor(callID, asString(payload["tool_name"]), scriptCallID, scriptStep)
			if etype == "session.tool_call.completed" {
				okValue := true
				call.Ok = &okValue
				content := asString(payload["content"])
				if content == "" {
					content = asString(payload["stdout"])
				}
				call.Content = content
				if raw, present := payload["exit_code"]; present && raw != nil {
					if number, ok := raw.(float64); ok {
						exit := int(number)
						call.ExitCode = &exit
					}
				}
			} else {
				okValue := false
				call.Ok = &okValue
				call.Error = asString(payload["error"])
				call.ErrorClass = asString(payload["error_class"])
			}
		}
	}
	for _, callID := range order {
		obs.ToolCalls = append(obs.ToolCalls, calls[callID])
	}
	if obs.SessionID == "" {
		for _, event := range events {
			if event.FlowSessionID != "" {
				obs.SessionID = event.FlowSessionID
				break
			}
		}
	}
	return obs, nil
}

// summary renders the JSON-serializable view written to observation.json.
func (o *Observation) summary() map[string]any {
	tools := make([]map[string]any, 0, len(o.ToolCalls))
	for _, call := range o.ToolCalls {
		tools = append(tools, map[string]any{
			"name":         call.Name,
			"tool_call_id": call.ToolCallID,
			"round":        call.Round,
			"ok":           call.Ok,
			"error_class":  call.ErrorClass,
			"exit_code":    call.ExitCode,
			"script_step":  call.ScriptStep,
		})
	}
	spans := make([]map[string]any, 0, len(o.TeamTurnSpans))
	for _, span := range o.TeamTurnSpans {
		var end any
		if span.EndSeq != nil {
			end = *span.EndSeq
		}
		spans = append(spans, map[string]any{
			"team_id":      span.TeamID,
			"team_turn_id": span.TeamTurnID,
			"start_seq":    span.StartSeq,
			"end_seq":      end,
		})
	}
	mailbox := make([]map[string]any, 0, len(o.MailboxEvents))
	for _, event := range o.MailboxEvents {
		mailbox = append(mailbox, map[string]any{
			"type":       event.Type,
			"message_id": event.MessageID,
			"to_team":    event.ToTeam,
			"kind":       event.Kind,
			"seq":        event.Seq,
		})
	}
	return map[string]any{
		"session_id":           o.SessionID,
		"status":               o.Status,
		"stop_reason":          o.StopReason,
		"awaiting":             o.Awaiting,
		"origin":               o.Origin,
		"error":                o.Error,
		"reply":                o.Reply,
		"user_input":           o.UserInput,
		"model_rounds":         len(o.ModelResponses),
		"tool_calls":           len(o.ToolCalls),
		"top_level_tool_calls": len(o.topLevelCalls()),
		"script_steps":         len(o.scriptSteps()),
		"tool_failures":        len(o.failedCalls()),
		"tool_failure_classes": o.failureClasses(),
		"usage":                o.Usage,
		"records":              o.Records,
		"records_consumed":     o.RecordsConsumed,
		"turn_origins":         o.TurnOrigins,
		"team_turn_spans":      spans,
		"team_turn_overlaps":   o.TeamTurnOverlaps,
		"mailbox_events":       mailbox,
		"compactions":          o.Compactions,
		"compaction_summaries": o.CompactionSummarys,
		"team_turns":           o.TeamTurns,
		"tools":                tools,
	}
}
