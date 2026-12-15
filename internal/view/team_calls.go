package view

import (
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// teamTurnSessionIndex maps a Team turn to the Team session it ran in.
//
// Only the flow layer writes team_session_id; the agent layer (tool calls,
// model responses) names the Team turn and leaves the session out, so an event
// that arrives without one is resolved through its turn instead of being filed
// under the Team (which drew one session as two rows).
func teamTurnSessionIndex(events []storage.SessionEvent) map[string]string {
	index := make(map[string]string, len(events))
	for _, event := range events {
		if event.TeamTurnID != "" && event.TeamSessionID != "" {
			index[event.TeamTurnID] = event.TeamSessionID
		}
	}
	return index
}

// eventSessionID resolves the Team session an event belongs to.
func eventSessionID(event storage.SessionEvent, turnToSession map[string]string) string {
	if event.TeamSessionID != "" {
		return event.TeamSessionID
	}
	if event.TeamTurnID != "" {
		if id := turnToSession[event.TeamTurnID]; id != "" {
			return id
		}
	}
	if event.CallTurnID != "" {
		// call_turn_id is "<team_turn_id>:<call>".
		if cut := strings.LastIndex(event.CallTurnID, ":"); cut > 0 {
			if id := turnToSession[event.CallTurnID[:cut]]; id != "" {
				return id
			}
		}
	}
	return ""
}

// callView is one call inside a user turn: an agent turn or a command turn.
//
// The transcript is a sequence of calls, not of Team sessions. A session is
// woken many times and runs several calls, and a call is what a reader reads as
// one step: what it thought, what it ran, what came back.
type callView struct {
	ID                 string         `json:"id"`
	CallID             string         `json:"call_id"`
	CallType           string         `json:"call_type,omitempty"`
	Team               string         `json:"team,omitempty"`
	TeamSessionID      string         `json:"team_session_id,omitempty"`
	Instance           int            `json:"instance,omitempty"`
	Seq                int64          `json:"seq"`
	StartedAt          *time.Time     `json:"started_at,omitempty"`
	DurationMS         int64          `json:"duration_ms,omitempty"`
	Status             string         `json:"status,omitempty"`
	Rounds             int            `json:"rounds,omitempty"`
	Tools              int            `json:"tools,omitempty"`
	ToolFailures       int            `json:"tool_failures,omitempty"`
	ToolFailureClasses map[string]int `json:"tool_failure_classes,omitempty"`
	PromptTokens       int            `json:"prompt_tokens,omitempty"`
	OutputTokens       int            `json:"output_tokens,omitempty"`
	Models             []string       `json:"models,omitempty"`
	Result             string         `json:"result,omitempty"`
	Products           []string       `json:"products,omitempty"`
	Verdict            string         `json:"verdict,omitempty"`
	Error              string         `json:"error,omitempty"`
	// Entry marks the agent the user addressed: the one belonging to the Team
	// session nothing dispatched. Its final call is what the turn answers with.
	Entry bool `json:"entry,omitempty"`

	startedAt  time.Time
	finishedAt time.Time
	rounds     map[int]bool
	responses  int
	flowTurnID string
}

// collectTurnCalls reports the calls a group ran, in first-seen order.
func collectTurnCalls(group []storage.SessionEvent, index map[string]*teamSessionInfo) []callView {
	turnToSession := teamTurnSessionIndex(group)
	views := make([]callView, 0, 8)
	byID := make(map[string]int)

	ensure := func(event storage.SessionEvent) *callView {
		position, seen := byID[event.CallTurnID]
		if seen {
			return &views[position]
		}
		view := callView{
			ID:         event.CallTurnID,
			CallID:     event.CallID,
			CallType:   string(event.CallType),
			Team:       event.TeamID,
			Seq:        event.Seq,
			flowTurnID: event.FlowTurnID,
		}
		if view.CallID == "" {
			if cut := strings.LastIndex(event.CallTurnID, ":"); cut >= 0 {
				view.CallID = event.CallTurnID[cut+1:]
			}
		}
		if session := eventSessionID(event, turnToSession); session != "" {
			view.TeamSessionID = session
			if info := index[session]; info != nil {
				view.Instance = info.Instance
				if view.Team == "" {
					view.Team = info.TeamID
				}
				view.Entry = info.DispatchedBy == ""
			}
		}
		views = append(views, view)
		byID[event.CallTurnID] = len(views) - 1
		return &views[len(views)-1]
	}

	for _, event := range group {
		if event.CallTurnID == "" {
			continue
		}
		switch event.Type {
		case types.EventAgentTurnStarted, types.EventCommandTurnStarted:
			view := ensure(event)
			if view.Team == "" {
				view.Team = event.TeamID
			}
			if view.CallType == "" {
				view.CallType = string(event.CallType)
			}
			if view.startedAt.IsZero() || event.Seq < view.Seq {
				view.Seq = event.Seq
				view.startedAt = event.CreatedAt
			}
		case types.EventAgentTurnCompleted, types.EventCommandTurnCompleted:
			view := ensure(event)
			view.finishedAt = event.CreatedAt
			result, ok := event.Payload["call_result"].(map[string]any)
			if !ok {
				continue
			}
			if status := stringField(result, "status"); status != "" {
				view.Status = status
			}
			if message := firstLine(stringField(result, "error")); message != "" && view.Error == "" {
				view.Error = message
			}
			if reply := firstLine(stringField(result, "reply")); reply != "" {
				view.Result = reply
			}
		case types.EventAgentModelResponse:
			view := ensure(event)
			view.responses++
			if usage, ok := event.Payload["usage"].(map[string]any); ok {
				view.PromptTokens += intField(usage, "prompt_tokens")
				view.OutputTokens += intField(usage, "completion_tokens")
			}
			if model := stringField(event.Payload, "model"); model != "" && !containsString(view.Models, model) {
				view.Models = append(view.Models, model)
			}
			if round, ok := event.Payload["round"].(float64); ok {
				if view.rounds == nil {
					view.rounds = make(map[int]bool, 4)
				}
				view.rounds[int(round)] = true
			}
			if reply := firstLine(stringField(event.Payload, "reply")); reply != "" {
				view.Result = reply
			}
		case types.EventToolCallStarted:
			view := ensure(event)
			view.Tools++
		case types.EventToolCallFailed:
			view := ensure(event)
			view.ToolFailures++
			if view.ToolFailureClasses == nil {
				view.ToolFailureClasses = make(map[string]int)
			}
			class := stringField(event.Payload, "error_class")
			if class == "" {
				class = "unknown"
			}
			view.ToolFailureClasses[class]++
			if message := firstLine(stringField(event.Payload, "error")); message != "" && view.Error == "" {
				view.Error = message
			}
		case types.EventSharedRecordPublished:
			record, ok := event.Payload["record"].(map[string]any)
			if !ok {
				break
			}
			producer, _ := record["producer"].(map[string]any)
			if producer == nil || stringField(producer, "call_turn_id") != event.CallTurnID {
				break
			}
			view := ensure(event)
			if name := stringField(record, "name"); name != "" && !containsString(view.Products, name) {
				view.Products = append(view.Products, name)
			}
			if view.Verdict == "" {
				view.Verdict = verdictOf(record)
			}
			if view.Result == "" {
				view.Result = firstLine(stringField(record, "summary"))
			}
			if view.Status == "" {
				view.Status = "completed"
			}
		}
	}

	stops := make(map[string]map[string]any)
	for _, event := range group {
		if event.Type == types.EventFlowTurnEnded {
			stops[event.FlowTurnID] = event.Payload
		}
	}

	for position := range views {
		view := &views[position]
		if view.rounds != nil {
			view.Rounds = len(view.rounds)
		} else {
			view.Rounds = view.responses
		}
		if view.Status == "" {
			if view.finishedAt.After(view.startedAt) || !view.finishedAt.IsZero() {
				view.Status = "completed"
			} else {
				view.Status = "running"
			}
		}
		// A turn that stopped before its call finished says why: a cancelled
		// turn is not a failure, and an errored one carries the reason.
		if view.Status == "running" {
			if stop := stops[view.flowTurnID]; stop != nil {
				switch stringField(stop, "stop_reason") {
				case "cancelled":
					view.Status = "cancelled"
				default:
					if message := firstLine(stringField(stop, "error")); message != "" {
						view.Status = "failed"
						if view.Error == "" {
							view.Error = message
						}
					} else {
						// The turn it ran in finished: the call finished with it.
						view.Status = "completed"
					}
				}
			}
		}
		if view.finishedAt.After(view.startedAt) {
			view.DurationMS = view.finishedAt.Sub(view.startedAt).Milliseconds()
		}
		if !view.startedAt.IsZero() {
			started := view.startedAt
			view.StartedAt = &started
		}
	}
	// A record without Team session info cannot say which session had no
	// dispatcher; the first call is the one the user addressed.
	hasEntry := false
	for position := range views {
		if views[position].Entry {
			hasEntry = true
			break
		}
	}
	if !hasEntry && len(views) > 0 {
		views[0].Entry = true
	}
	return views
}
