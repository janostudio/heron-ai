// Package recovery derives, from one session's event timeline alone, which
// executions a previous run left unfinished.
//
// It is shared so the flow runtime's recovery status and the derived session
// index answer the same question with the same rule: one implementation, two
// readers.
package recovery

import (
	"encoding/json"
	"sort"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// LiveIndex names the executions running in this process right now: their
// started events have no completion yet simply because they have not finished,
// so they must not be reported as interrupted. Sessions are keyed by the Team
// session instance (and, for events written before instances existed, by Team).
type LiveIndex struct {
	Sessions map[string]bool
	Teams    map[string]bool
}

func (l LiveIndex) running(event storage.SessionEvent) bool {
	if event.TeamSessionID != "" {
		return l.Sessions[event.TeamSessionID]
	}
	return l.Teams[event.TeamID]
}

// Executions reports the executions the event stream shows as started but
// never finished (flow turns, team turns and calls alike).
func Executions(events []storage.SessionEvent, live LiveIndex) []types.InterruptedExecution {
	type started struct {
		event storage.SessionEvent
		input string
	}
	startedCalls := make(map[string]started)
	startedTeams := make(map[string]started)
	startedFlows := make(map[string]started)
	completedCalls := make(map[string]bool)
	completedTeams := make(map[string]bool)
	completedFlows := make(map[string]bool)
	waitingCalls := make(map[string]bool)
	waitingTeams := make(map[string]bool)
	waitingFlows := make(map[string]bool)
	resolvedCalls := make(map[string]bool)
	resolvedTeams := make(map[string]bool)
	resolvedFlows := make(map[string]bool)
	failedCalls := make(map[string]bool)
	failedTeams := make(map[string]bool)
	type startedSeq struct {
		seq    int64
		turnID string
	}
	// Starts per Team session instance, for the latest-attempt rule below. A
	// later non-failed attempt in the same instance supersedes an earlier
	// dangling one; a failed attempt does not, so the earlier target stays
	// retryable instead of disappearing after one bad retry.
	callStartsBySession := make(map[string][]startedSeq)
	teamStartsBySession := make(map[string][]startedSeq)
	// abandonSeq is the last point the reader abandoned unfinished work. A
	// started execution from before it is closed even though no terminal event
	// was appended for it.
	abandonSeq := int64(0)

	for _, event := range events {
		switch event.Type {
		case types.EventFlowTurnStarted:
			startedFlows[event.FlowTurnID] = started{event: event, input: payloadString(event.Payload, "input")}
		case types.EventFlowTurnEnded:
			// One terminal event: what happens next depends on whether it is
			// still waiting for someone, not on the event name.
			if payloadString(event.Payload, "awaiting") != "" {
				// A FlowTurn that ended waiting is not interrupted; it stays
				// resumable by design.
				waitingFlows[event.FlowTurnID] = true
			} else {
				completedFlows[event.FlowTurnID] = true
			}
		case types.EventTeamTurnStarted:
			startedTeams[event.TeamTurnID] = started{event: event, input: payloadString(event.Payload, "input")}
			if event.TeamSessionID != "" {
				teamStartsBySession[event.TeamSessionID] = append(teamStartsBySession[event.TeamSessionID], startedSeq{seq: event.Seq, turnID: event.TeamTurnID})
			}
		case types.EventTeamTurnEnded:
			if payloadString(event.Payload, "awaiting") != "" {
				waitingTeams[event.TeamTurnID] = true
				waitingFlows[event.FlowTurnID] = true
			} else {
				completedTeams[event.TeamTurnID] = true
				if reason := payloadString(event.Payload, "stop_reason"); reason == string(types.StopFailed) || reason == string(types.StopCancelled) {
					failedTeams[event.TeamTurnID] = true
				}
			}
		case types.EventAgentTurnStarted, types.EventCommandTurnStarted, types.EventWebhookTurnStarted:
			startedCalls[event.CallTurnID] = started{event: event, input: payloadString(event.Payload, "input")}
			if event.TeamSessionID != "" {
				callStartsBySession[event.TeamSessionID] = append(callStartsBySession[event.TeamSessionID], startedSeq{seq: event.Seq, turnID: event.CallTurnID})
			}
		case types.EventAgentTurnCompleted, types.EventCommandTurnCompleted, types.EventWebhookTurnCompleted:
			completedCalls[event.CallTurnID] = true
			if _, ok := event.Payload["call_result"]; ok {
				var result types.CallResult
				if decoded, err := decodeMap(event.Payload["call_result"], &result); decoded && err == nil &&
					(result.Status == types.TurnFailed || result.Status == types.TurnCancelled) {
					failedCalls[event.CallTurnID] = true
				}
			}
		case types.EventAgentTurnWaitingInput, types.EventAgentTurnWaitingTool, types.EventAgentTurnWaitingApproval:
			waitingCalls[event.CallTurnID] = true
			waitingTeams[event.TeamTurnID] = true
			waitingFlows[event.FlowTurnID] = true
		case types.EventRecoveryCompleted, types.EventRecoveryFailed:
			if event.CallTurnID != "" {
				resolvedCalls[event.CallTurnID] = true
			}
			if event.TeamTurnID != "" {
				resolvedTeams[event.TeamTurnID] = true
			}
			if event.FlowTurnID != "" {
				resolvedFlows[event.FlowTurnID] = true
			}
		case types.EventRecoveryAbandoned:
			if event.Seq > abandonSeq {
				abandonSeq = event.Seq
			}
		}
	}

	var interrupted []types.InterruptedExecution
	interruptedTeamIDs := make(map[string]bool)
	interruptedFlowIDs := make(map[string]bool)
	superseded := func(event storage.SessionEvent, starts map[string][]startedSeq, failed map[string]bool) bool {
		if event.TeamSessionID == "" {
			return false
		}
		for _, other := range starts[event.TeamSessionID] {
			if other.seq > event.Seq && !failed[other.turnID] {
				return true
			}
		}
		return false
	}
	for turnID, item := range startedCalls {
		if completedCalls[turnID] ||
			waitingCalls[turnID] ||
			resolvedCalls[turnID] ||
			resolvedTeams[item.event.TeamTurnID] ||
			resolvedFlows[item.event.FlowTurnID] ||
			(abandonSeq > 0 && item.event.Seq < abandonSeq) ||
			live.running(item.event) ||
			superseded(item.event, callStartsBySession, failedCalls) {
			continue
		}
		interrupted = append(interrupted, interruptedFromEvent("call_turn", item.event, item.input))
		interruptedTeamIDs[item.event.TeamTurnID] = true
		interruptedFlowIDs[item.event.FlowTurnID] = true
	}
	for turnID, item := range startedTeams {
		if completedTeams[turnID] || waitingTeams[turnID] || resolvedTeams[turnID] ||
			interruptedTeamIDs[turnID] || (abandonSeq > 0 && item.event.Seq < abandonSeq) ||
			live.running(item.event) || superseded(item.event, teamStartsBySession, failedTeams) {
			continue
		}
		interrupted = append(interrupted, interruptedFromEvent("team_turn", item.event, item.input))
		interruptedFlowIDs[item.event.FlowTurnID] = true
	}
	for turnID, item := range startedFlows {
		if completedFlows[turnID] || waitingFlows[turnID] || resolvedFlows[turnID] ||
			interruptedFlowIDs[turnID] || (abandonSeq > 0 && item.event.Seq < abandonSeq) {
			continue
		}
		interrupted = append(interrupted, interruptedFromEvent("flow_turn", item.event, item.input))
	}
	SortInterrupted(interrupted)
	return interrupted
}

func interruptedFromEvent(kind string, event storage.SessionEvent, input string) types.InterruptedExecution {
	safe := kind == "flow_turn" || kind == "team_turn"
	reason := "call execution may have side effects; inspect before retry"
	if safe {
		reason = "retrying the containing Team/Flow may repeat downstream work"
	}
	return types.InterruptedExecution{
		Kind:          kind,
		FlowTurnID:    event.FlowTurnID,
		TeamID:        event.TeamID,
		TeamSessionID: event.TeamSessionID,
		TeamTurnID:    event.TeamTurnID,
		CallID:        event.CallID,
		CallTurnID:    event.CallTurnID,
		CallType:      event.CallType,
		Attempt:       event.Attempt,
		RecoveryOf:    event.RecoveryOf,
		StartedSeq:    event.Seq,
		StartedAt:     event.CreatedAt,
		Input:         input,
		CallerTeam:    payloadString(event.Payload, "caller_team"),
		StartedEvent:  event.Type,
		SafeToRetry:   safe,
		RetryReason:   reason,
	}
}

// SortInterrupted orders the list so the same session always reports the same
// order: the rows are grouped by target ids.
func SortInterrupted(items []types.InterruptedExecution) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].CallTurnID+items[i].TeamTurnID+items[i].FlowTurnID <
			items[j].CallTurnID+items[j].TeamTurnID+items[j].FlowTurnID
	})
}

func payloadString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	value, ok := payload[key]
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return text
}

// decodeMap decodes one payload entry into target. It reports whether the
// entry existed at all.
func decodeMap(value any, target any) (bool, error) {
	if value == nil {
		return false, nil
	}
	if raw, ok := value.(json.RawMessage); ok {
		return true, json.Unmarshal(raw, target)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return true, err
	}
	return true, json.Unmarshal(data, target)
}
