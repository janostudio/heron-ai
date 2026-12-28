package types

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// TurnStatus is the single-dimension status of one *call* (agent / command /
// webhook). Those layers only ever need to say "finished" or "waiting", so one
// enum is enough there.
//
// FlowTurn and TeamTurn do NOT use it: their terminal state is the pair
// TurnStopReason + TurnAwaiting, because a turn can finish (how) while still
// waiting for someone (who).
type TurnStatus string

const (
	TurnCreated         TurnStatus = "created"
	TurnRunning         TurnStatus = "running"
	TurnWaitingInput    TurnStatus = "waiting_input"
	TurnWaitingTool     TurnStatus = "waiting_tool"
	TurnWaitingApproval TurnStatus = "waiting_approval"
	TurnCompleted       TurnStatus = "completed"
	TurnFailed          TurnStatus = "failed"
	TurnCancelled       TurnStatus = "cancelled"
)

// TurnStopReason answers "how did this turn end", one dimension only.
//
// The vocabulary follows the Agent Client Protocol's stopReason so a consumer
// that already speaks ACP does not need a second translation table.
type TurnStopReason string

const (
	StopEndTurn      TurnStopReason = "end_turn"
	StopMaxRounds    TurnStopReason = "max_rounds"
	StopMaxToolCalls TurnStopReason = "max_tool_calls"
	StopMaxTokens    TurnStopReason = "max_tokens"
	StopCancelled    TurnStopReason = "cancelled"
	StopRefusal      TurnStopReason = "refusal"
	StopFailed       TurnStopReason = "failed"
)

// TurnAwaiting answers "who is the turn waiting for". Empty means nothing is
// pending: the turn is over. It is deliberately separate from StopReason —
// "finished, waiting for the user" and "finished, waiting for approval" are the
// same stop reason with different blockers.
type TurnAwaiting string

const (
	AwaitingUser     TurnAwaiting = "user"
	AwaitingTool     TurnAwaiting = "tool"
	AwaitingApproval TurnAwaiting = "approval"
)

// NextAction is the small routing protocol shared by FlowRuntime and
// TeamRuntime.
type NextAction string

// The routing actions. Teams are peers, so each action is defined by the
// activation relationship rather than by a Team's role:
//
//   - proceed: the Team is done. It follows the binding's on_proceed, or goes
//     back to the Team that activated it; the entry has no activator, so the
//     FlowTurn ends and waits for the user.
//   - return: send the result back to a named Team, by default the activator.
//   - coordinate: hand the decision back to the activator. It is what a failure
//     becomes. The entry has no activator, so the user decides.
//   - activate: run the named Teams. The Team must declare them in can_activate.
//   - fail: end the FlowTurn as failed.
//   - wait_tool, wait_approval: pause until the pending tool task or approval
//     is resolved.
const (
	NextProceed      NextAction = "proceed"
	NextReturn       NextAction = "return"
	NextCoordinate   NextAction = "coordinate"
	NextWaitTool     NextAction = "wait_tool"
	NextWaitApproval NextAction = "wait_approval"
	NextFail         NextAction = "fail"
	NextActivate     NextAction = "activate"
)

// Route is a Team or Flow routing decision. Teams is used by activate;
// CallerTeam is populated by runtime when a result returns to its caller.
type Route struct {
	Action     NextAction `yaml:"action" json:"action"`
	Teams      []string   `yaml:"teams,omitempty" json:"teams,omitempty"`
	CallerTeam string     `yaml:"caller_team,omitempty" json:"caller_team,omitempty"`
	Reason     string     `yaml:"reason,omitempty" json:"reason,omitempty"`

	// FromRecord names a record whose verdict picks the next Teams, instead of a
	// fixed list. It is what makes a classification usable: a judgement written
	// into a record by one Call is read by the Flow to choose where to go, and
	// the decision stays in configuration rather than in code.
	//
	// The verdict is read from the record's Data["verdict"]. Any Call that
	// writes that field can drive it, which is why this lives on Route and not
	// on the classifier.
	FromRecord string `yaml:"from_record,omitempty" json:"from_record,omitempty"`
	// FromField names the record Data field that carries the value used to pick
	// a routes entry. Empty means RecordVerdictKey ("verdict"). A route that
	// branches on a field the producing Call already writes (an answer's phase,
	// say) does not need a classifier to copy it into a verdict first.
	FromField string `yaml:"from_field,omitempty" json:"from_field,omitempty"`
	// Routes maps a verdict to the Teams it activates. Keys are matched
	// literally against the recorded verdict. An entry with an empty Teams list
	// is a deliberate stop: the round ends without waking anybody, instead of
	// falling back to the activator.
	Routes map[string][]string `yaml:"routes,omitempty" json:"routes,omitempty"`
	// Default is where an unmatched verdict goes. Required once Routes is set:
	// a classifier can answer with something the Flow did not anticipate, and
	// that answer needs a destination rather than a dead end.
	Default []string `yaml:"default,omitempty" json:"default,omitempty"`
}

// RecordVerdictKey is the field inside a record's Data that a Route reads.
const RecordVerdictKey = "verdict"

// VerdictOf returns the verdict a record carries, and whether it carries one.
func VerdictOf(record SharedRecord) (string, bool) {
	return recordFieldOf(record, RecordVerdictKey)
}

// recordFieldOf reads one string field out of a record's Data.
func recordFieldOf(record SharedRecord, field string) (string, bool) {
	if record.Data == nil || field == "" {
		return "", false
	}
	value, ok := record.Data[field]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	text = strings.TrimSpace(text)
	return text, text != ""
}

// ResolveTargets returns the Teams a record-driven Route selects, and whether
// they came from an explicit routes entry. An explicit entry with no teams
// means "stop here": the caller must not fall back to the activator, because
// the routing table named this verdict to say nobody should be woken.
//
// Fallback order: the verdict's own entry, then Default. It never invents a
// destination: an empty result with explicit=false means "nobody to activate",
// which the caller treats the same as a fixed route with no teams.
func (r Route) ResolveTargets(records []SharedRecord) ([]string, bool) {
	want := strings.TrimSpace(r.FromRecord)
	if want == "" {
		return append([]string(nil), r.Teams...), false
	}
	field := strings.TrimSpace(r.FromField)
	if field == "" {
		field = RecordVerdictKey
	}
	// The last record with that name wins: a loop can produce the same record
	// more than once, and the newest judgement is the one that applies now.
	verdict := ""
	for index := len(records) - 1; index >= 0; index-- {
		if records[index].Name != want {
			continue
		}
		if value, ok := recordFieldOf(records[index], field); ok {
			verdict = value
			break
		}
	}
	if verdict != "" {
		if teams, ok := r.Routes[verdict]; ok {
			return append([]string(nil), teams...), true
		}
	}
	return append([]string(nil), r.Default...), false
}

// ResolveFromRecords returns the Teams a record-driven Route selects.
func (r Route) ResolveFromRecords(records []SharedRecord) []string {
	teams, _ := r.ResolveTargets(records)
	return teams
}

// ValidateRouting rejects a route that can never work.
func (r Route) ValidateRouting(context string) error {
	from := strings.TrimSpace(r.FromRecord)
	if from == "" {
		if strings.TrimSpace(r.FromField) != "" {
			return fmt.Errorf("%s: from_field requires from_record (nothing selects a verdict)", context)
		}
		if len(r.Routes) > 0 || len(r.Default) > 0 {
			return fmt.Errorf("%s: routes/default require from_record (nothing selects a verdict)", context)
		}
		return nil
	}
	if len(r.Teams) > 0 {
		return fmt.Errorf("%s: from_record %q cannot be combined with a fixed teams list", context, from)
	}
	if len(r.Routes) == 0 {
		return fmt.Errorf("%s: from_record %q needs at least one routes entry", context, from)
	}
	if len(r.Default) == 0 {
		return fmt.Errorf(
			"%s: from_record %q needs default (a verdict the routes do not list would otherwise strand the turn)",
			context, from)
	}
	for verdict := range r.Routes {
		if strings.TrimSpace(verdict) == "" {
			return fmt.Errorf("%s: routes has an empty verdict key", context)
		}
	}
	return nil
}

// UnmarshalYAML accepts both:
//
//	on_proceed: [research, fix]
//
// and:
//
//	on_proceed:
//	  action: proceed
//	  teams: [research, fix]
//
// The short list form means "proceed and activate these fixed teams".
func (r *Route) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.SequenceNode {
		var teams []string
		if err := node.Decode(&teams); err != nil {
			return err
		}
		r.Action = NextProceed
		r.Teams = teams
		return nil
	}

	type routeAlias Route
	var decoded routeAlias
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*r = Route(decoded)
	return nil
}

// FlowTurn represents one user input or external trigger handled by a
// FlowSession.
type FlowTurn struct {
	ID            string         `yaml:"id" json:"id"`
	FlowSessionID string         `yaml:"flow_session_id" json:"flow_session_id"`
	Attempt       int            `yaml:"attempt" json:"attempt"`
	RecoveryOf    string         `yaml:"recovery_of,omitempty" json:"recovery_of,omitempty"`
	Input         string         `yaml:"input" json:"input"`
	ContextBlocks []ContextBlock `yaml:"context_blocks,omitempty" json:"context_blocks,omitempty"`
	// 终态只有两个维度：怎么结束、在等谁。
	StopReason TurnStopReason `yaml:"stop_reason,omitempty" json:"stop_reason,omitempty"`
	Awaiting   TurnAwaiting   `yaml:"awaiting,omitempty" json:"awaiting,omitempty"`
	Next       *Route         `yaml:"next,omitempty" json:"next,omitempty"`
	RecordIDs  []string       `yaml:"record_ids,omitempty" json:"record_ids,omitempty"`
	StartedAt  time.Time      `yaml:"started_at" json:"started_at"`
	FinishedAt *time.Time     `yaml:"finished_at,omitempty" json:"finished_at,omitempty"`
	// Origin records who started the turn: the caller ("user"), a mailbox
	// wake-up ("mailbox"), or a tool/approval resume ("resume"). A consumer
	// that only relays user-facing answers needs it because a session may run
	// several turns per user message and only one of them answers the user.
	Origin string `yaml:"origin,omitempty" json:"origin,omitempty"`
	// Intermediate marks a turn whose reply is an internal step: a Team
	// handing work or a result to its activator. Such a turn contributes to
	// the conversation but its Reply is not an answer for the caller.
	Intermediate bool `yaml:"intermediate,omitempty" json:"intermediate,omitempty"`
}

// TeamTurn represents one invocation of a TeamSession.
type TeamTurn struct {
	ID            string `yaml:"id" json:"id"`
	FlowTurnID    string `yaml:"flow_turn_id" json:"flow_turn_id"`
	TeamSessionID string `yaml:"team_session_id" json:"team_session_id"`
	TeamID        string `yaml:"team_id" json:"team_id"`
	Attempt       int    `yaml:"attempt" json:"attempt"`
	RecoveryOf    string `yaml:"recovery_of,omitempty" json:"recovery_of,omitempty"`
	CallerTeam    string `yaml:"caller_team,omitempty" json:"caller_team,omitempty"`
	// 终态只有两个维度：怎么结束、在等谁。
	StopReason TurnStopReason `yaml:"stop_reason,omitempty" json:"stop_reason,omitempty"`
	Awaiting   TurnAwaiting   `yaml:"awaiting,omitempty" json:"awaiting,omitempty"`
	Next       *Route         `yaml:"next,omitempty" json:"next,omitempty"`
	RecordIDs  []string       `yaml:"record_ids,omitempty" json:"record_ids,omitempty"`
	StartedAt  time.Time      `yaml:"started_at" json:"started_at"`
	FinishedAt *time.Time     `yaml:"finished_at,omitempty" json:"finished_at,omitempty"`
}

// AgentTurn represents one request/response execution by an Agent Call.
// Model and Tool calls remain implementation details inside it.
type AgentTurn struct {
	ID             string     `yaml:"id" json:"id"`
	TeamTurnID     string     `yaml:"team_turn_id" json:"team_turn_id"`
	AgentSessionID string     `yaml:"agent_session_id" json:"agent_session_id"`
	CallID         string     `yaml:"call_id" json:"call_id"`
	Attempt        int        `yaml:"attempt" json:"attempt"`
	RecoveryOf     string     `yaml:"recovery_of,omitempty" json:"recovery_of,omitempty"`
	Status         TurnStatus `yaml:"status" json:"status"`
	RecordIDs      []string   `yaml:"record_ids,omitempty" json:"record_ids,omitempty"`
	StartedAt      time.Time  `yaml:"started_at" json:"started_at"`
	FinishedAt     *time.Time `yaml:"finished_at,omitempty" json:"finished_at,omitempty"`
}

// CommandTurn represents one direct command execution by a Team call.
type CommandTurn struct {
	ID         string     `yaml:"id" json:"id"`
	TeamTurnID string     `yaml:"team_turn_id" json:"team_turn_id"`
	CallID     string     `yaml:"call_id" json:"call_id"`
	Attempt    int        `yaml:"attempt" json:"attempt"`
	RecoveryOf string     `yaml:"recovery_of,omitempty" json:"recovery_of,omitempty"`
	Status     TurnStatus `yaml:"status" json:"status"`
	RecordIDs  []string   `yaml:"record_ids,omitempty" json:"record_ids,omitempty"`
	StartedAt  time.Time  `yaml:"started_at" json:"started_at"`
	FinishedAt *time.Time `yaml:"finished_at,omitempty" json:"finished_at,omitempty"`
}

// WebhookTurn represents one direct HTTP execution by a Team call.
type WebhookTurn struct {
	ID         string     `yaml:"id" json:"id"`
	TeamTurnID string     `yaml:"team_turn_id" json:"team_turn_id"`
	CallID     string     `yaml:"call_id" json:"call_id"`
	Attempt    int        `yaml:"attempt" json:"attempt"`
	RecoveryOf string     `yaml:"recovery_of,omitempty" json:"recovery_of,omitempty"`
	Status     TurnStatus `yaml:"status" json:"status"`
	RecordIDs  []string   `yaml:"record_ids,omitempty" json:"record_ids,omitempty"`
	StartedAt  time.Time  `yaml:"started_at" json:"started_at"`
	FinishedAt *time.Time `yaml:"finished_at,omitempty" json:"finished_at,omitempty"`
}
