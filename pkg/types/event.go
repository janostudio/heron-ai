package types

import (
	"fmt"
	"strings"
	"time"
)

// EventHeader is the common envelope shared by all three layer event streams.
// The Seq is globally monotonic per FlowSession (allocated by the storage
// layer), so events from flow.jsonl / team.jsonl / agent.jsonl can be
// re-ordered into a single timeline when needed.
//
// The id fields keep their internal names (flow_session_id / flow_turn_id):
// they identify layer objects whose Go types are FlowSession / FlowTurn, and
// renaming the fields would touch every producer and consumer for no wire
// benefit. The event `type` values, by contrast, are the public vocabulary and
// live in the `session.` namespace below.
type EventHeader struct {
	Seq           int64     `json:"seq"`
	EventID       string    `json:"event_id"`
	Type          string    `json:"type"`
	FlowSessionID string    `json:"flow_session_id,omitempty"`
	FlowTurnID    string    `json:"flow_turn_id,omitempty"`
	TeamSessionID string    `json:"team_session_id,omitempty"`
	TeamTurnID    string    `json:"team_turn_id,omitempty"`
	TeamID        string    `json:"team_id,omitempty"`
	CallID        string    `json:"call_id,omitempty"`
	CallTurnID    string    `json:"call_turn_id,omitempty"`
	CallType      CallType  `json:"call_type,omitempty"`
	Attempt       int       `json:"attempt,omitempty"`
	RecoveryOf    string    `json:"recovery_of,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// Flow event types (flow.jsonl).
//
// Every event lives in the `session.` namespace; the second segment names the
// object and the last one the action. Actions are past tense: an event records
// something that already happened, not a state to be reached.
const (
	EventFlowSessionCreated = "session.created"
	EventFlowSessionUpdated = "session.updated"
	EventFlowTurnStarted    = "session.turn.started"
	// EventFlowTurnEnded is the single turn-terminal event: how the turn ended
	// (stop_reason) and who it is waiting for (awaiting) are separate fields in
	// the payload, so a consumer never has to map event name to status.
	EventFlowTurnEnded = "session.turn.ended"
	// EventTurnRecalled records that a user turn was recalled: it no longer
	// counts as part of the conversation, and the model must not see it again.
	//
	// It is an event rather than a delete because the log is the record: a
	// reader that drops lines cannot tell "this never happened" from "someone
	// rewrote history", and a concurrent append may land on a half-read file.
	// The payload lists every turn it covers, so readers reach the same answer
	// without re-deriving the parent chain.
	EventTurnRecalled    = "session.turn.recalled"
	EventTeamTurnStarted = "session.team_turn.started"
	// EventTeamTurnEnded mirrors EventFlowTurnEnded one level down.
	EventTeamTurnEnded         = "session.team_turn.ended"
	EventSharedRecordPublished = "session.record.published"
	// EventSharedRecordConsumed records that a Team is being handed an existing
	// record. It exists so a display layer can say which Team uses which
	// production ("B → A") without duplicating the content: the production is
	// shown once, at its producer, and every use is an edge.
	EventSharedRecordConsumed = "session.record.consumed"
	// EventSharedRecordDelivered records that a route wake handed a callee's
	// conclusion records to a target Team. The Team tool result of the same
	// dispatch carries the same conclusion; this marker is what lets the
	// tool-result wake-up skip a turn the route wake already answered.
	EventSharedRecordDelivered = "session.record.delivered"
	// EventUserInputInjected records that a message the user sent while a turn
	// was running was handed to that turn instead of waiting for the next one.
	// The mailbox's own delivered event follows it; this one carries the text so
	// a reader can see what the model was told, and when.
	EventUserInputInjected = "session.user_input.injected"
	// EventUserInputRouted records which node a user message was routed to and
	// why, so a reader can reconstruct why a message bypassed or entered the
	// flow without reading process logs.
	EventUserInputRouted = "session.user_input.routed"

	// EventDefinitionPublished records that a definition was written and
	// published from inside a turn. It lives on the session because that is
	// where a reader looks for "what changed under me", and the definition tree
	// itself has no event stream: without this, a change made through Define
	// leaves no trace anyone can find after the fact.
	EventDefinitionPublished = "session.definition.published"
	EventRecoveryRequested   = "session.recovery.requested"
	EventRecoveryCompleted   = "session.recovery.completed"
	// EventRecoveryFailed closes a target whose retry failed for good (the
	// checkpoint was written under a definition that no longer exists): it is
	// no longer reported as interrupted, so later /recovery calls stop retrying.
	EventRecoveryFailed = "session.recovery.failed"
	// EventRecoveryAbandoned records that the reader gave up on the unfinished
	// executions of this session (a cancel): every execution that started
	// before this event is no longer reported as interrupted.
	EventRecoveryAbandoned = "session.recovery.abandoned"

	// Mailbox events (also recorded in flow.jsonl).
	EventMailboxMessageEnqueued  = "session.mailbox.message.enqueued"
	EventMailboxMessageClaimed   = "session.mailbox.message.claimed"
	EventMailboxMessageDelivered = "session.mailbox.message.delivered"
	EventMailboxMessageDead      = "session.mailbox.message.dead"
	EventMailboxBatchDispatched  = "session.mailbox.batch.dispatched"

	// Self-scheduled wake-ups (also recorded in flow.jsonl). The payload
	// carries the whole WakeupRecord, so replay can rebuild the pending set
	// without a second store. A wake-up performs no work, so these are the
	// only states it has.
	EventWakeupCreated   = "session.wakeup.created"
	EventWakeupFired     = "session.wakeup.fired"
	EventWakeupSkipped   = "session.wakeup.skipped"
	EventWakeupCancelled = "session.wakeup.cancelled"
	EventWakeupExpired   = "session.wakeup.expired"

	// External event triggers (also recorded in flow.jsonl). One delivery
	// leaves a trace even when nothing ran: a dropped event with no record
	// can only be explained from process logs.
	EventEventReceived  = "session.event.received"
	EventEventDuplicate = "session.event.duplicate"
	EventEventFiltered  = "session.event.filtered"
	EventEventSkipped   = "session.event.skipped"

	// Cron schedule turns (recorded in the cron's dedicated session flow.jsonl).
	// One occurrence leaves one of these traces: claimed when the claim file was
	// taken, then completed, skipped or missed depending on how it ended.
	EventCronClaimed         = "session.cron.claimed"
	EventCronCompleted       = "session.cron.completed"
	EventCronSkipped         = "session.cron.skipped"
	EventCronMissed          = "session.cron.missed"
	EventCronSessionReplaced = "session.cron.session_replaced"
)

// Team event types (team.jsonl).
const (
	EventTeamSessionCreated    = "session.team_session.created"
	EventTeamSessionUpdated    = "session.team_session.updated"
	EventAgentSessionCreated   = "session.agent_session.created"
	EventAgentSessionUpdated   = "session.agent_session.updated"
	EventAgentTurnStarted      = "session.agent_turn.started"
	EventAgentTurnCompleted    = "session.agent_turn.completed"
	EventAgentTurnWaitingInput = "session.agent_turn.idle"
	EventAgentTurnWaitingTool  = "session.agent_turn.waiting_tool"
	// EventAgentTurnProgress marks a checkpoint taken between tool batches: the
	// turn was running, its results are all in the conversation, and a later
	// process can pick it up from here without re-running any of them.
	EventAgentTurnProgress        = "session.agent_turn.progress"
	EventAgentTurnWaitingApproval = "session.agent_turn.waiting_approval"
	EventApprovalRequested        = "session.approval.requested"
	EventApprovalResolved         = "session.approval.resolved"
	EventCommandTurnStarted       = "session.command_turn.started"
	EventCommandTurnCompleted     = "session.command_turn.completed"
	EventWebhookTurnStarted       = "session.webhook_turn.started"
	EventWebhookTurnCompleted     = "session.webhook_turn.completed"
)

// Agent event types (agent.jsonl).
const (
	EventAgentModelResponse = "session.agent.model_response"
	EventAgentFeedback      = "session.agent.feedback"
	EventToolCallStarted    = "session.tool_call.started"
	EventToolCallCompleted  = "session.tool_call.completed"
	EventToolCallFailed     = "session.tool_call.failed"
	EventContextCompacted   = "session.context.compacted"

	// EventAgentModelRetry records one retryable model failure and the wait
	// before the next attempt. Retries are invisible to the turn result unless
	// something records them; this is the event that makes backoff observable.
	EventAgentModelRetry = "session.agent.model_retry"
	// EventRuleInjected records that a conditional rule entered this turn's
	// context because a tool touched a matching path. The rule body is not in the
	// payload: it is already in agent.jsonl's request, and repeating it here
	// would double the size of the event for a reader who has both files.
	EventRuleInjected = "session.rule.injected"
)

// ValidateTrigger checks an origin/trigger pair as a transport received it.
// An empty origin means a person's turn; "event" and "schedule" are external
// triggers and carry an identity. An unknown origin is refused rather than
// defaulted: falling back would silently lose who started the turn.
func ValidateTrigger(origin string, trigger *TriggerInfo) error {
	switch origin {
	case "", "user":
		return nil
	case "event", "schedule":
		if trigger == nil {
			return fmt.Errorf("trigger is required when origin is %q", origin)
		}
		if strings.TrimSpace(trigger.Source) == "" {
			return fmt.Errorf("trigger.source is required when origin is %q", origin)
		}
		if strings.TrimSpace(trigger.EventID) == "" {
			return fmt.Errorf("trigger.event_id is required when origin is %q", origin)
		}
		return nil
	default:
		return fmt.Errorf("unknown origin %q (use user, event or schedule)", origin)
	}
}

// triggerFieldNames are the trigger fields a filter or dispatch path may name.
var triggerFieldNames = []string{"source", "event_id", "type", "fired_at", "kind"}

// ValidateEventPath checks one event field path. A path is either a trigger
// field ("trigger.<name>") or a payload field expression ("payload.a.b"). The
// trigger namespace is a closed set because anything else can never resolve,
// and a path that cannot resolve would silently never match.
func ValidateEventPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("event field path is required")
	}
	if rest, ok := strings.CutPrefix(path, "trigger."); ok {
		for _, name := range triggerFieldNames {
			if rest == name {
				return nil
			}
		}
		return fmt.Errorf("event field path %q names unknown trigger field %q (valid: %s)",
			path, rest, strings.Join(triggerFieldNames, ", "))
	}
	if rest, ok := strings.CutPrefix(path, "payload."); ok {
		if rest == "" {
			return fmt.Errorf("event field path %q has an empty payload path", path)
		}
		for _, segment := range strings.Split(rest, ".") {
			if segment == "" {
				return fmt.Errorf("event field path %q has an empty segment", path)
			}
		}
		return nil
	}
	return fmt.Errorf("event field path %q must start with payload. or trigger", path)
}

// SplitEventFilter splits "path == value" into its halves and validates the
// path. The config loader and the runtime matcher share this so the two cannot
// disagree about what a filter means.
func SplitEventFilter(filter string) (path, want string, ok bool) {
	parts := strings.SplitN(filter, "==", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	path = strings.TrimSpace(parts[0])
	want = strings.TrimSpace(parts[1])
	if path == "" || want == "" {
		return "", "", false
	}
	if err := ValidateEventPath(path); err != nil {
		return "", "", false
	}
	return path, want, true
}

// ValidateEventTargeting refuses an external event delivery that names its own
// target. An event's destination comes from the Flow's event subscription, so a
// team/task_key/new_instance on the request would be overwritten and the caller
// would never learn it had no effect.
func ValidateEventTargeting(origin, team, taskKey string, newInstance bool) error {
	if origin != "event" && origin != "schedule" {
		return nil
	}
	if strings.TrimSpace(team) != "" {
		return fmt.Errorf("origin %q starts a turn at the Team its event subscription names; drop team", origin)
	}
	if strings.TrimSpace(taskKey) != "" {
		return fmt.Errorf("origin %q starts a turn at the Team its event subscription names; drop task_key", origin)
	}
	if newInstance {
		return fmt.Errorf("origin %q starts a turn at the Team its event subscription names; drop new_instance", origin)
	}
	return nil
}
