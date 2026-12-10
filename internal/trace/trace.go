// Package trace assembles one session's event stream into nested spans.
//
// The events already carry the identities that matter — flow turn, team turn, call
// turn, round, tool call — but they arrive as a flat sequence. Answering "where did
// the four seconds go" from that sequence means pairing starts with ends by hand,
// and every reader (the page, a diagnostic Agent, a person with jq) was doing it
// slightly differently.
//
// The assembly lives here rather than in a client because it is a reading of the
// record, not a feature of any one view: the same tree answers the page's waterfall,
// the Record tool's question and an operator's curl.
package trace

import (
	"fmt"
	"sort"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Kind names what a span measures.
type Kind string

const (
	KindFlowTurn  Kind = "flow_turn"
	KindTeamTurn  Kind = "team_turn"
	KindAgentTurn Kind = "agent_turn"
	KindModel     Kind = "model_round"
	KindTool      Kind = "tool_call"
)

// Span is one unit of work: it started, it ended, and it has a parent.
//
// Timing is reported as unknown rather than zero when the record cannot supply it
// (an event written by an older build, a round that never answered): a zero
// duration reads as "instant", which is a different claim from "not measured".
type Span struct {
	ID         string         `json:"id"`
	ParentID   string         `json:"parent_id,omitempty"`
	Kind       Kind           `json:"kind"`
	Name       string         `json:"name"`
	TeamID     string         `json:"team_id,omitempty"`
	CallID     string         `json:"call_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	Model      string         `json:"model,omitempty"`
	Round      int            `json:"round,omitempty"`
	Start      time.Time      `json:"start"`
	End        time.Time      `json:"end,omitempty"`
	DurationMS int64          `json:"duration_ms"`
	Status     string         `json:"status"`
	Timing     string         `json:"timing"`
	Detail     map[string]any `json:"detail,omitempty"`
}

// Totals answers the question the tree exists for, in one place.
//
// ModelMS and ToolMS can overlap when calls run in parallel, so they are not shares
// of WallMS: the honest statement is "this much time went to model calls, this much
// to tools, and the rest is the engine".
type Totals struct {
	WallMS          int64 `json:"wall_ms"`
	ModelMS         int64 `json:"model_ms"`
	ToolMS          int64 `json:"tool_ms"`
	OrchestrationMS int64 `json:"orchestration_ms"`
	ModelCalls      int   `json:"model_calls"`
	ToolCalls       int   `json:"tool_calls"`
	FailedTools     int   `json:"failed_tools"`
}

// Trace is one session's spans, flat and ordered, with parent links.
type Trace struct {
	SessionID string  `json:"session_id"`
	Spans     []*Span `json:"spans"`
	Totals    Totals  `json:"totals"`
}

// Span statuses.
const (
	StatusOK              = "ok"
	StatusFailed          = "failed"
	StatusRunning         = "running"
	StatusWaitingApproval = "waiting_approval"
)

// How the numbers were obtained.
const (
	TimingMeasured = "measured"
	TimingUnknown  = "unknown"
)

type builder struct {
	byID map[string]*Span
	all  []*Span
}

func newBuilder() *builder {
	return &builder{byID: make(map[string]*Span, 16)}
}

func (b *builder) span(id string, kind Kind, name string) *Span {
	if existing, ok := b.byID[id]; ok {
		return existing
	}
	span := &Span{ID: id, Kind: kind, Name: name, Timing: TimingUnknown}
	b.byID[id] = span
	b.all = append(b.all, span)
	return span
}

// Build turns one session's ordered events into a span tree.
//
// A malformed record never fails the whole read: a span with unknown timing is
// still a useful row, and refusing to draw anything because one event is odd would
// hide the other nine hundred.
func Build(sessionID string, events []storage.SessionEvent) *Trace {
	b := newBuilder()
	for _, event := range events {
		b.consume(event)
	}
	b.finish()
	return &Trace{SessionID: sessionID, Spans: b.sorted(), Totals: b.totals()}
}

func (b *builder) consume(event storage.SessionEvent) {
	switch event.Type {
	case types.EventFlowTurnStarted:
		span := b.span(turnID(event), KindFlowTurn, "turn")
		span.Start = event.CreatedAt
		span.Timing = TimingMeasured
		span.Status = StatusRunning

	case types.EventFlowTurnEnded:
		span := b.span(turnID(event), KindFlowTurn, "turn")
		span.End = event.CreatedAt
		span.Timing = TimingMeasured
		span.Status = StatusOK
		if stop := fieldString(event.Payload, "stop_reason"); stop != "" {
			span.Detail = mergeDetail(span.Detail, map[string]any{"stop_reason": stop})
		}
		if awaiting := fieldString(event.Payload, "awaiting"); awaiting != "" {
			span.Detail = mergeDetail(span.Detail, map[string]any{"awaiting": awaiting})
			if awaiting == "approval" {
				span.Status = StatusWaitingApproval
			}
		}

	case types.EventTeamTurnStarted:
		turn := objectOf(event.Payload, "team_turn")
		id := objString(turn, "id")
		if id == "" {
			id = fmt.Sprintf("%s:team:%d", event.FlowTurnID, event.Seq)
		}
		teamID := objString(turn, "team_id")
		if teamID == "" {
			teamID = event.TeamID
		}
		span := b.span(id, KindTeamTurn, "team "+orDash(teamID))
		span.ParentID = event.FlowTurnID
		span.TeamID = teamID
		span.Start = event.CreatedAt
		span.Timing = TimingMeasured
		span.Status = StatusRunning

	case types.EventTeamTurnEnded:
		turn := objectOf(objectOf(event.Payload, "team_result"), "turn")
		if turn == nil {
			turn = objectOf(event.Payload, "team_turn")
		}
		id := objString(turn, "id")
		if id == "" {
			return
		}
		span := b.span(id, KindTeamTurn, "team "+orDash(objString(turn, "team_id")))
		if span.ParentID == "" {
			span.ParentID = event.FlowTurnID
		}
		if teamID := objString(turn, "team_id"); teamID != "" {
			span.TeamID = teamID
		}
		span.End = event.CreatedAt
		if finished, ok := objTime(turn, "finished_at"); ok {
			span.End = finished
		}
		span.Timing = TimingMeasured
		span.Status = StatusOK
		if stop := objString(turn, "stop_reason"); stop != "" {
			span.Detail = mergeDetail(span.Detail, map[string]any{"stop_reason": stop})
		}
		if next := objectOf(turn, "next"); next != nil {
			if action := objString(next, "action"); action != "" {
				span.Detail = mergeDetail(span.Detail, map[string]any{"next_action": action})
			}
		}

	case types.EventAgentTurnStarted:
		span := b.span(agentTurnID(event), KindAgentTurn, "agent "+orDash(agentName(event)))
		span.ParentID = event.TeamTurnID
		span.TeamID = event.TeamID
		span.CallID = event.CallID
		span.Start = event.CreatedAt
		span.Timing = TimingMeasured
		span.Status = StatusRunning

	case types.EventAgentTurnCompleted:
		span := b.span(agentTurnID(event), KindAgentTurn, "agent "+orDash(agentName(event)))
		if span.ParentID == "" {
			span.ParentID = event.TeamTurnID
		}
		span.End = event.CreatedAt
		if span.Start.IsZero() {
			span.Start = span.End
			span.Timing = TimingUnknown
		} else {
			span.Timing = TimingMeasured
		}
		span.Status = StatusOK
		if result := objectOf(event.Payload, "call_result"); result != nil {
			if message := objString(result, "error"); message != "" {
				span.Status = StatusFailed
				span.Detail = mergeDetail(span.Detail, map[string]any{"error": message})
			}
		}

	case types.EventAgentModelResponse:
		round := fieldInt(event.Payload, "round")
		parent := agentTurnID(event)
		spanID := fieldString(event.Payload, "span_id")
		if spanID == "" {
			spanID = ModelSpanID(parent, round)
		}
		span := b.span(spanID, KindModel,
			fmt.Sprintf("model round %d", round))
		span.ParentID = parent
		span.TeamID = event.TeamID
		span.CallID = event.CallID
		span.Round = round
		span.Model = fieldString(event.Payload, "model")
		span.Status = StatusOK
		span.End = event.CreatedAt
		switch {
		case fieldTime(event.Payload, "started_at") != nil:
			span.Start = *fieldTime(event.Payload, "started_at")
			span.Timing = TimingMeasured
		case fieldInt(event.Payload, "duration_ms") > 0:
			span.Start = span.End.Add(-time.Duration(fieldInt(event.Payload, "duration_ms")) * time.Millisecond)
			span.Timing = TimingMeasured
		default:
			// An older build recorded the answer but not the call: the row is
			// still useful, it just cannot be measured.
			span.Start = span.End
			span.Timing = TimingUnknown
		}
		if usage := objectOf(event.Payload, "usage"); usage != nil {
			span.Detail = mergeDetail(span.Detail, map[string]any{
				"prompt_tokens":     objInt(usage, "prompt_tokens"),
				"completion_tokens": objInt(usage, "completion_tokens"),
				"total_tokens":      objInt(usage, "total_tokens"),
			})
		}
		if finish := fieldString(event.Payload, "finish_reason"); finish != "" {
			span.Detail = mergeDetail(span.Detail, map[string]any{"finish_reason": finish})
		}

	case types.EventToolCallStarted:
		span := b.span(toolSpanID(event), KindTool, "tool "+orDash(fieldString(event.Payload, "tool_name")))
		span.ParentID = agentTurnID(event)
		span.TeamID = event.TeamID
		span.CallID = event.CallID
		span.ToolName = fieldString(event.Payload, "tool_name")
		span.Round = fieldInt(event.Payload, "round")
		span.Start = event.CreatedAt
		span.Timing = TimingMeasured
		span.Status = StatusRunning

	case types.EventToolCallCompleted, types.EventToolCallFailed:
		span := b.span(toolSpanID(event), KindTool, "tool "+orDash(fieldString(event.Payload, "tool_name")))
		if span.ParentID == "" {
			span.ParentID = agentTurnID(event)
		}
		if span.ToolName == "" {
			span.ToolName = fieldString(event.Payload, "tool_name")
		}
		span.End = event.CreatedAt
		if span.Start.IsZero() {
			span.Start = span.End
			span.Timing = TimingUnknown
		} else {
			span.Timing = TimingMeasured
		}
		span.Status = StatusOK
		if event.Type == types.EventToolCallFailed {
			span.Status = StatusFailed
			if message := fieldString(event.Payload, "error"); message != "" {
				span.Detail = mergeDetail(span.Detail, map[string]any{"error": message})
			}
		}
	}
}

// finish computes durations, and refuses to let a span end before it started.
func (b *builder) finish() {
	for _, span := range b.all {
		if span.Start.IsZero() || span.End.IsZero() {
			continue
		}
		duration := span.End.Sub(span.Start)
		if duration < 0 {
			duration = 0
			span.Timing = TimingUnknown
		}
		span.DurationMS = duration.Milliseconds()
	}
}

func (b *builder) sorted() []*Span {
	spans := make([]*Span, len(b.all))
	copy(spans, b.all)
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].Start.Equal(spans[j].Start) {
			return spans[i].ID < spans[j].ID
		}
		return spans[i].Start.Before(spans[j].Start)
	})
	return spans
}

// totals adds up the session: wall time is the flow turns, model and tool time are
// sums over their spans, and orchestration is what is left.
func (b *builder) totals() Totals {
	var totals Totals
	var earliest, latest time.Time
	for _, span := range b.all {
		if span.Kind == KindFlowTurn {
			totals.WallMS += span.DurationMS
		}
		switch span.Kind {
		case KindModel:
			if span.DurationMS > 0 {
				totals.ModelMS += span.DurationMS
			}
			totals.ModelCalls++
		case KindTool:
			totals.ToolCalls++
			if span.DurationMS > 0 {
				totals.ToolMS += span.DurationMS
			}
			if span.Status == StatusFailed {
				totals.FailedTools++
			}
		}
		if !span.Start.IsZero() && (earliest.IsZero() || span.Start.Before(earliest)) {
			earliest = span.Start
		}
		if !span.End.IsZero() && (latest.IsZero() || span.End.After(latest)) {
			latest = span.End
		}
	}
	if totals.WallMS == 0 && !earliest.IsZero() && !latest.IsZero() {
		totals.WallMS = latest.Sub(earliest).Milliseconds()
	}
	totals.OrchestrationMS = totals.WallMS - totals.ModelMS - totals.ToolMS
	if totals.OrchestrationMS < 0 {
		// Parallel calls make model+tool time exceed the wall clock; the honest
		// answer is "overlapped", not a negative remainder.
		totals.OrchestrationMS = 0
	}
	return totals
}

func turnID(event storage.SessionEvent) string {
	if turn := objectOf(event.Payload, "turn"); turn != nil {
		if id := objString(turn, "id"); id != "" {
			return id
		}
	}
	return event.FlowTurnID
}

func agentTurnID(event storage.SessionEvent) string {
	if event.CallTurnID != "" {
		return event.CallTurnID
	}
	return fmt.Sprintf("%s:%s:%d", event.FlowTurnID, event.CallID, event.Seq)
}

func agentName(event storage.SessionEvent) string {
	if name := fieldString(event.Payload, "agent"); name != "" {
		return name
	}
	if turn := objectOf(event.Payload, "agent_turn"); turn != nil {
		if id := objString(turn, "agent_id"); id != "" {
			return id
		}
	}
	return event.CallID
}

func toolSpanID(event storage.SessionEvent) string {
	if id := fieldString(event.Payload, "span_id"); id != "" {
		return id
	}
	toolCallID := fieldString(event.Payload, "tool_call_id")
	if toolCallID == "" {
		toolCallID = fmt.Sprintf("tool:%d", event.Seq)
	}
	return ToolSpanID(agentTurnID(event), toolCallID)
}

func orDash(value string) string {
	if value == "" {
		return "?"
	}
	return value
}

func mergeDetail(existing map[string]any, extra map[string]any) map[string]any {
	if existing == nil {
		existing = make(map[string]any, len(extra))
	}
	for key, value := range extra {
		existing[key] = value
	}
	return existing
}
