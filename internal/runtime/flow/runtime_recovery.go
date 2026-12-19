package flow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// interruptedExecutions reports the executions the event stream shows as
// started but never finished. liveTeams names the Teams executing in this
// process right now: their team_turns (and the calls under them) look identical
// to a crash's leftovers — started with no completion — but they are still
// running, so they must not be reported as interrupted. Without this, a
// status query during a dispatched Team's round would mark its session
// interrupted and refuse further input.
// liveIndex answers "is this execution still live?" for both current events
// (keyed by TeamSessionID) and events written before instances existed (no
// session id, keyed by TeamID).
type liveIndex struct {
	sessions map[string]bool
	teams    map[string]bool
}

func (l liveIndex) running(event storage.SessionEvent) bool {
	if event.TeamSessionID != "" {
		return l.sessions[event.TeamSessionID]
	}
	return l.teams[event.TeamID]
}

func (r *Runtime) liveIndexFor(sessionID string) liveIndex {
	return liveIndex{
		sessions: r.liveTeamSessionsFor(sessionID),
		teams:    r.liveTeamsFor(sessionID),
	}
}

func interruptedExecutions(events []storage.SessionEvent, live liveIndex) []types.InterruptedExecution {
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
			if raw, ok := event.Payload["call_result"]; ok {
				var result types.CallResult
				if err := decodeValue(raw, &result); err == nil &&
					(result.Status == types.TurnFailed || result.Status == types.TurnCancelled) {
					failedCalls[event.CallTurnID] = true
				}
			}
		case types.EventAgentTurnWaitingInput, types.EventAgentTurnWaitingTool, types.EventAgentTurnWaitingApproval:
			waitingCalls[event.CallTurnID] = true
			waitingTeams[event.TeamTurnID] = true
			waitingFlows[event.FlowTurnID] = true
		case types.EventRecoveryCompleted:
			if event.CallTurnID != "" {
				resolvedCalls[event.CallTurnID] = true
			}
			if event.TeamTurnID != "" {
				resolvedTeams[event.TeamTurnID] = true
			}
			if event.FlowTurnID != "" {
				resolvedFlows[event.FlowTurnID] = true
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
			live.running(item.event) ||
			superseded(item.event, callStartsBySession, failedCalls) {
			continue
		}
		execution := interruptedFromEvent("call_turn", item.event, item.input)
		interrupted = append(interrupted, execution)
		interruptedTeamIDs[item.event.TeamTurnID] = true
		interruptedFlowIDs[item.event.FlowTurnID] = true
	}
	for turnID, item := range startedTeams {
		if completedTeams[turnID] || waitingTeams[turnID] || resolvedTeams[turnID] ||
			interruptedTeamIDs[turnID] || live.running(item.event) || superseded(item.event, teamStartsBySession, failedTeams) {
			continue
		}
		execution := interruptedFromEvent("team_turn", item.event, item.input)
		interrupted = append(interrupted, execution)
		interruptedFlowIDs[item.event.FlowTurnID] = true
	}
	for turnID, item := range startedFlows {
		if completedFlows[turnID] || waitingFlows[turnID] || resolvedFlows[turnID] ||
			interruptedFlowIDs[turnID] {
			continue
		}
		interrupted = append(interrupted, interruptedFromEvent("flow_turn", item.event, item.input))
	}
	sortInterrupted(interrupted)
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

// replayBlocker names the first call a retry would re-execute although its
// definition forbids replay, together with the policy it carries.
//
// Retry restarts the Team turn from its first call, so every command and
// webhook on the way runs again under RecoveryOf. Those two executors refuse
// unless the call opted in, and that refusal arrives after the retry was
// accepted — the new turn dies at once with a message about replay policy
// rather than anything a reader can act on. Knowing it beforehand is what lets
// the refusal name the call and the way out.
//
// The check is over the whole Team definition, not only the calls the
// interrupted turn had reached: the retry replays the turn from its start, so a
// command further down the sequence runs too. A call guarded by a branch that
// this turn would not take is therefore reported as well — offering a retry
// that dies is the worse error, since the reader cannot tell it apart from a
// hang.
func replayBlocker(defs *types.Definitions, teamID string) (string, string) {
	if teamID == "" || defs == nil {
		return "", ""
	}
	team, ok := defs.Teams[teamID]
	if !ok {
		return "", ""
	}
	// Sorted, so the same Team always names the same call: walking the map
	// would report a different one per request.
	ids := make([]string, 0, len(team.Calls))
	for id := range team.Calls {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		call := team.Calls[id]
		switch call.Type {
		case types.CallCommand:
			if call.Command != nil && !callReplayable(call.Command.ReplayPolicy, call.Command.IdempotencyKey) {
				return id, call.Command.ReplayPolicy
			}
		case types.CallWebhook:
			if call.Webhook != nil && !callReplayable(call.Webhook.ReplayPolicy, call.Webhook.IdempotencyKey) {
				return id, call.Webhook.ReplayPolicy
			}
		}
	}
	return "", ""
}

// callReplayable mirrors what the two executors accept for a replayed call:
// allow always passes, idempotent needs a key to deduplicate on, and anything
// else — including the empty default — is refused.
func callReplayable(policy, idempotencyKey string) bool {
	switch policy {
	case types.ReplayAllow:
		return true
	case types.ReplayIdempotent:
		return strings.TrimSpace(idempotencyKey) != ""
	}
	return false
}

// replayBlockedReason says what forbids the retry and what works instead.
func replayBlockedReason(teamID, callID, policy string) string {
	stated := `"" (defaults to never)`
	switch policy {
	case types.ReplayIdempotent:
		stated = `"idempotent" without an idempotency_key`
	case "":
	default:
		stated = fmt.Sprintf("%q", policy)
	}
	return fmt.Sprintf(
		"retrying re-runs Team %q from its start and would re-execute call %q; its replay_policy is %s, so the engine refuses the replay. Undo the interrupted turn and send the message again, or set replay_policy: allow (or idempotent with an idempotency_key) on that call",
		teamID, callID, stated)
}

// markReplayBlocked withdraws "safe to retry" from the turns a retry cannot
// actually run. Without it the status promises a recovery the definition
// forbids, and the retry fails milliseconds later with a policy message.
func (r *Runtime) markReplayBlocked(defs *types.Definitions, items []types.InterruptedExecution) {
	for index := range items {
		callID, policy := replayBlocker(defs, items[index].TeamID)
		if callID == "" {
			continue
		}
		items[index].SafeToRetry = false
		items[index].RetryReason = replayBlockedReason(items[index].TeamID, callID, policy)
	}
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

type pendingAgentResumeInfo struct {
	FlowTurnID   string
	TeamID       string
	TeamTurnID   string
	CallID       string
	CallTurnID   string
	CallerTeam   string
	Attempt      int
	CheckpointID string
	TaskID       string
	Status       types.TurnStatus
}

type pendingTeamResumeInfo struct {
	FlowTurnID       string
	TeamID           string
	TeamTurnID       string
	CallerTeam       string
	Attempt          int
	CallResults      map[string]types.CallResult
	PendingToolTasks []types.PendingToolTask
	PendingApprovals []types.AgentPendingApproval
}

// pendingTeamResumes returns every Team waiting on a Tool or an approval, most
// recent first. It used to return a single Team, which was safe while only one
// Team could be paused at a time; with several Teams running at once more than
// one can be paused, and a caller that took only the first would silently drop
// the others. Callers therefore decide what to do with the whole set.
func pendingTeamResumes(events []storage.SessionEvent) []pendingTeamResumeInfo {
	var resumes []pendingTeamResumeInfo
	seen := make(map[string]bool)
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		if event.Type != types.EventTeamTurnEnded {
			continue
		}
		if awaiting := payloadString(event.Payload, "awaiting"); awaiting != string(types.AwaitingTool) &&
			awaiting != string(types.AwaitingApproval) {
			continue
		}
		if event.TeamTurnID != "" && seen[event.TeamTurnID] {
			continue
		}
		info, ok := pendingTeamResumeFromEvent(event)
		if !ok {
			continue
		}
		if event.TeamTurnID != "" {
			seen[event.TeamTurnID] = true
		}
		resumes = append(resumes, info)
	}
	return resumes
}

// orphanedWaitingExecutions reports Teams paused on a Tool task that is no
// longer in the store.
//
// This is the one waiting state that cannot be resumed. pendingTasksReady loads
// the task to decide whether the Team may continue; a missing record makes it
// fail rather than wait. Since interruptedExecutions treats every waiting turn
// as resumable — correct until the thing being waited for is gone — such a
// session ends up with no path: Resume fails with "task not found", HandleInput
// refuses a session waiting on a Tool, and Recover reports nothing. Reporting
// it as interrupted is what turns a dead session into a recoverable one.
//
// Only a definite "not found" counts. Any other read error means the store
// could not answer, which is not evidence the task is gone: turning a transient
// IO failure into "your session is unrecoverable" is the worse mistake.
func (r *Runtime) orphanedWaitingExecutions(ctx context.Context, events []storage.SessionEvent) []types.InterruptedExecution {
	if r.tasks == nil {
		return nil
	}
	// pendingTeamResumeInfo carries no TeamSessionID, and recovery targets the
	// instance rather than the Team, so take it from the last event naming the
	// turn.
	lastEvent := make(map[string]storage.SessionEvent)
	for _, event := range events {
		if event.TeamTurnID != "" {
			lastEvent[event.TeamTurnID] = event
		}
	}

	var orphaned []types.InterruptedExecution
	for _, team := range pendingTeamResumes(events) {
		if len(team.PendingToolTasks) == 0 {
			continue
		}
		missing := ""
		for _, item := range team.PendingToolTasks {
			// An empty task id means the event did not record what the Team is
			// waiting for — a malformed or older event, not evidence the task is
			// gone. Only a definitive "not found" counts as orphaned; anything
			// else leaves the sitting state as it is.
			if item.TaskID == "" {
				continue
			}
			if _, err := r.tasks.Load(ctx, item.TaskID); errors.Is(err, types.ErrToolTaskNotFound) {
				missing = item.TaskID
				break
			}
		}
		if missing == "" {
			continue
		}
		event := lastEvent[team.TeamTurnID]
		orphaned = append(orphaned, types.InterruptedExecution{
			Kind:          "team_turn",
			FlowTurnID:    team.FlowTurnID,
			TeamID:        team.TeamID,
			TeamSessionID: event.TeamSessionID,
			TeamTurnID:    team.TeamTurnID,
			Attempt:       team.Attempt,
			CallerTeam:    team.CallerTeam,
			StartedEvent:  string(event.Type),
			SafeToRetry:   true,
			RetryReason: "the pending Tool task " + missing +
				" no longer exists, so this turn can never continue; retrying re-runs the Team turn from its start",
		})
	}
	return orphaned
}

// pendingTeamForApproval narrows a set of paused Teams to the one owning the
// given approval request. An approval is addressed by RequestID, so this is
// what keeps two Teams paused on approvals from being confused for each other.
func pendingTeamForApproval(teams []pendingTeamResumeInfo, requestID string) (pendingTeamResumeInfo, bool) {
	for _, team := range teams {
		for _, approval := range team.PendingApprovals {
			if approval.RequestID == requestID {
				return team, true
			}
		}
		for _, callResult := range team.CallResults {
			if callResult.Status != types.TurnWaitingApproval || callResult.PendingApproval == nil {
				continue
			}
			if callResult.PendingApproval.RequestID == requestID {
				return team, true
			}
		}
	}
	return pendingTeamResumeInfo{}, false
}

func pendingTeamResumeFromEvent(event storage.SessionEvent) (pendingTeamResumeInfo, bool) {
	info := pendingTeamResumeInfo{
		FlowTurnID:  event.FlowTurnID,
		TeamID:      event.TeamID,
		TeamTurnID:  event.TeamTurnID,
		CallerTeam:  payloadString(event.Payload, "caller_team"),
		Attempt:     event.Attempt,
		CallResults: make(map[string]types.CallResult),
	}
	if raw, ok := event.Payload["team_result"]; ok {
		var result types.TeamTurnResult
		if err := decodeValue(raw, &result); err == nil {
			info.TeamID = result.Turn.TeamID
			if info.TeamID == "" {
				info.TeamID = event.TeamID
			}
			if info.TeamTurnID == "" {
				info.TeamTurnID = result.Turn.ID
			}
			if info.FlowTurnID == "" {
				info.FlowTurnID = result.Turn.FlowTurnID
			}
			if info.Attempt == 0 {
				info.Attempt = result.Turn.Attempt
			}
			info.CallerTeam = result.Turn.CallerTeam
			info.CallResults = result.CallResults
			info.PendingToolTasks = append(info.PendingToolTasks, result.PendingToolTasks...)
			info.PendingApprovals = append(info.PendingApprovals, result.PendingApprovals...)
			for callID, callResult := range result.CallResults {
				if callResult.Status != types.TurnWaitingTool {
					continue
				}
				if hasPendingCall(info.PendingToolTasks, callID) {
					continue
				}
				info.PendingToolTasks = append(info.PendingToolTasks, types.PendingToolTask{
					CallID:       callID,
					CallTurnID:   callResult.CallTurnID,
					AgentID:      callResult.AgentID,
					TaskID:       callResult.TaskID,
					CheckpointID: callResult.CheckpointID,
					Status:       callResult.Status,
				})
			}
		}
	}
	hasApproval := false
	for _, callResult := range info.CallResults {
		if callResult.Status == types.TurnWaitingApproval &&
			callResult.PendingApproval != nil {
			hasApproval = true
			break
		}
	}
	if len(info.PendingToolTasks) == 0 && !hasApproval {
		return pendingTeamResumeInfo{}, false
	}
	return info, true
}

func hasPendingCall(items []types.PendingToolTask, callID string) bool {
	for _, item := range items {
		if item.CallID == callID {
			return true
		}
	}
	return false
}

// pendingProgressResume finds the checkpoint of an agent turn that stopped in
// the middle of ordinary work: tool results were all in the conversation, and
// that is where a later process can pick the turn up without re-running them.
//
// It is only a resume point when nothing closed the turn after it. A completed
// turn, or one of the waiting states, means the turn is either over or already
// handled by the waiting paths.
func pendingProgressResume(events []storage.SessionEvent) (pendingAgentResumeInfo, bool) {
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		if event.Type == types.EventAgentTurnProgress {
			checkpointID := payloadString(event.Payload, "checkpoint_id")
			if checkpointID == "" {
				continue
			}
			return pendingAgentResumeInfo{
				FlowTurnID:   event.FlowTurnID,
				TeamID:       event.TeamID,
				TeamTurnID:   event.TeamTurnID,
				CallID:       event.CallID,
				CallTurnID:   event.CallTurnID,
				CallerTeam:   payloadString(event.Payload, "caller_team"),
				Attempt:      event.Attempt,
				CheckpointID: checkpointID,
				Status:       types.TurnRunning,
			}, true
		}
		if event.Type == types.EventAgentTurnCompleted ||
			event.Type == types.EventAgentTurnWaitingInput ||
			event.Type == types.EventAgentTurnWaitingTool ||
			event.Type == types.EventAgentTurnWaitingApproval {
			return pendingAgentResumeInfo{}, false
		}
	}
	return pendingAgentResumeInfo{}, false
}

func pendingAgentResume(events []storage.SessionEvent) (pendingAgentResumeInfo, bool) {
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		if event.Type != types.EventAgentTurnWaitingInput &&
			event.Type != types.EventAgentTurnWaitingTool {
			continue
		}
		checkpointID := payloadString(event.Payload, "checkpoint_id")
		if raw, ok := event.Payload["call_result"]; ok {
			var result types.CallResult
			if err := decodeValue(raw, &result); err == nil {
				if checkpointID == "" {
					checkpointID = result.CheckpointID
				}
			}
		}
		if checkpointID == "" {
			continue
		}
		return pendingAgentResumeInfo{
			FlowTurnID:   event.FlowTurnID,
			TeamID:       event.TeamID,
			TeamTurnID:   event.TeamTurnID,
			CallID:       event.CallID,
			CallTurnID:   event.CallTurnID,
			CallerTeam:   payloadString(event.Payload, "caller_team"),
			Attempt:      event.Attempt,
			CheckpointID: checkpointID,
			TaskID:       payloadString(event.Payload, "task_id"),
			Status: func() types.TurnStatus {
				if event.Type == types.EventAgentTurnWaitingTool {
					return types.TurnWaitingTool
				}
				return types.TurnWaitingInput
			}(),
		}, true
	}
	// No waiting state: the turn may still have stopped mid-work, in which case
	// the last progress checkpoint is where it left off.
	return pendingProgressResume(events)
}

func sortInterrupted(items []types.InterruptedExecution) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].CallTurnID+items[i].TeamTurnID+items[i].FlowTurnID <
			items[j].CallTurnID+items[j].TeamTurnID+items[j].FlowTurnID
	})
}

func recoveryHistory(events []storage.SessionEvent) []types.RecoveryEvent {
	history := make([]types.RecoveryEvent, 0)
	for _, event := range events {
		var status string
		switch event.Type {
		case types.EventRecoveryRequested:
			status = "requested"
		case types.EventRecoveryCompleted:
			status = "completed"
		default:
			continue
		}
		recovery, _ := event.Payload["request"].(map[string]any)
		if recovery == nil {
			recovery = map[string]any{}
		}
		action, _ := recovery["action"].(string)
		target, _ := recovery["target_turn_id"].(string)
		reason, _ := recovery["reason"].(string)
		history = append(history, types.RecoveryEvent{
			Seq:          event.Seq,
			EventID:      event.EventID,
			Status:       status,
			Action:       types.RecoveryAction(action),
			TargetTurnID: target,
			Attempt:      event.Attempt,
			Reason:       reason,
			CreatedAt:    event.CreatedAt,
		})
	}
	return history
}

func recoveryTargetID(target types.InterruptedExecution) string {
	if target.CallTurnID != "" {
		return target.CallTurnID
	}
	if target.TeamTurnID != "" {
		return target.TeamTurnID
	}
	return target.FlowTurnID
}

func selectInterrupted(items []types.InterruptedExecution, target string) (types.InterruptedExecution, error) {
	if target != "" {
		for _, item := range items {
			if item.CallTurnID == target || item.TeamTurnID == target || item.FlowTurnID == target {
				return item, nil
			}
		}
		return types.InterruptedExecution{}, fmt.Errorf("interrupted turn %q not found", target)
	}
	if len(items) == 1 {
		return items[0], nil
	}
	return types.InterruptedExecution{}, fmt.Errorf("multiple interrupted executions; target_turn_id is required")
}

func recoveryInput(req types.RecoveryRequest, target types.InterruptedExecution) string {
	if strings.TrimSpace(req.Input) != "" {
		return req.Input
	}
	if strings.TrimSpace(req.Reason) != "" {
		return req.Reason
	}
	if strings.TrimSpace(target.Input) != "" {
		return target.Input
	}
	// A turn started by a wake-up has no text of its own, and a Team given an
	// empty input has nothing to answer: say what happened instead.
	return "The previous execution was interrupted before it finished; continue the task from the current state."
}

func recoverySummary(items []types.InterruptedExecution) string {
	if len(items) == 0 {
		return ""
	}
	return fmt.Sprintf("%d interrupted execution(s) require explicit recovery action", len(items))
}

func recoveryDeliveryID(target types.InterruptedExecution) string {
	if target.CallTurnID != "" {
		return "recovery:" + target.CallTurnID
	}
	return "recovery:" + target.TeamTurnID
}

func latestTeamSessionRecord(events []storage.SessionEvent, id string) (types.TeamSession, bool) {
	var found types.TeamSession
	ok := false
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
			session, decoded := decodeTeamSession(event.Payload)
			if decoded && session.ID == id {
				// Copy by value so a later event cannot mutate the returned record.
				found, ok = session, true
			}
		}
	}
	return found, ok
}

func argString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func argTime(args map[string]any, key string) time.Time {
	switch value := args[key].(type) {
	case time.Time:
		return value
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
		if err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func argDispatchedBy(args map[string]any) *types.TeamSessionRef {
	raw, ok := args["dispatched_by"].(map[string]any)
	if !ok {
		return nil
	}
	ref := &types.TeamSessionRef{
		TeamSessionID: argString(raw, "team_session_id"),
		CallID:        argString(raw, "call_id"),
		AgentTurnID:   argString(raw, "agent_turn_id"),
		ToolCallID:    argString(raw, "tool_call_id"),
	}
	if ref.TeamSessionID == "" && ref.CallID == "" && ref.AgentTurnID == "" {
		return nil
	}
	return ref
}

// resumableTeamSpec rebuilds the call spec of a dispatched Team whose run was
// interrupted, from the durable TeamRun task and the instance it created. The
// spec keeps the same task_key and dispatcher so RunTeam finds the same
// instance and continues its conversation instead of starting a new task.
func (r *Runtime) resumableTeamSpec(
	ctx context.Context,
	sessionID string,
	events []storage.SessionEvent,
	target types.InterruptedExecution,
) (types.TeamCallSpec, bool) {
	if r == nil || r.tasks == nil || target.TeamID == "" || target.TeamSessionID == "" {
		return types.TeamCallSpec{}, false
	}
	binding, ok := r.definitions.Snapshot().Flow.Teams[target.TeamID]
	if !ok || !binding.EffectiveLifecycle().IsIsolated() {
		return types.TeamCallSpec{}, false
	}
	teamSession, ok := latestTeamSessionRecord(events, target.TeamSessionID)
	if !ok || strings.TrimSpace(teamSession.TaskKey) == "" {
		return types.TeamCallSpec{}, false
	}
	checkpointID, ok := latestProgressCheckpoint(events, target)
	if !ok {
		return types.TeamCallSpec{}, false
	}
	if r.checkpoints != nil {
		if _, err := r.checkpoints.Load(ctx, checkpointID); err != nil {
			return types.TeamCallSpec{}, false
		}
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return types.TeamCallSpec{}, false
	}
	var latest *types.ToolTask
	for index := range tasks {
		task := tasks[index]
		if task.ToolName != types.ToolNameTeamRun || task.FlowSessionID != sessionID {
			continue
		}
		if task.Status != types.ToolTaskFailed {
			continue
		}
		if argString(task.Arguments, "team_id") != teamSession.TeamID ||
			argString(task.Arguments, "task_key") != teamSession.TaskKey {
			continue
		}
		if latest == nil || task.CreatedAt.After(latest.CreatedAt) {
			copied := task
			latest = &copied
		}
	}
	if latest == nil {
		return types.TeamCallSpec{}, false
	}
	spec := types.TeamCallSpec{
		FlowSessionID:      sessionID,
		CallerTeam:         argString(latest.Arguments, "caller_team"),
		TeamID:             argString(latest.Arguments, "team_id"),
		CallID:             argString(latest.Arguments, "call_id"),
		AgentTurnID:        argString(latest.Arguments, "agent_turn_id"),
		TaskKey:            argString(latest.Arguments, "task_key"),
		Item:               latest.Arguments["item"],
		DispatchParams:     dispatchParamsArg(latest.Arguments, "params"),
		Authorization:      teamSession.Authorization,
		Subscriptions:      teamSession.Subscriptions,
		DispatchedBy:       teamSession.DispatchedBy,
		DispatchedAt:       argTime(latest.Arguments, "dispatched_at"),
		RecordSince:        argTime(latest.Arguments, "record_since"),
		ResumeCallID:       target.CallID,
		ResumeCheckpointID: checkpointID,
	}
	if spec.DispatchedBy == nil {
		spec.DispatchedBy = argDispatchedBy(latest.Arguments)
	}
	if spec.CallerTeam == "" && spec.DispatchedBy != nil {
		spec.CallerTeam = teamOfTeamSessionID(spec.DispatchedBy.TeamSessionID)
	}
	if spec.TeamID == "" {
		spec.TeamID = teamSession.TeamID
	}
	if spec.CallID == "" && spec.DispatchedBy != nil {
		spec.CallID = spec.DispatchedBy.CallID
	}
	return spec, true
}

// latestProgressCheckpoint returns the newest progress checkpoint recorded
// for the interrupted call turn. Resuming from it continues the conversation
// exactly where the tool batch left it, avoiding a replay of event records that
// may end in the middle of a tool batch.
func latestProgressCheckpoint(events []storage.SessionEvent, target types.InterruptedExecution) (string, bool) {
	checkpoint := ""
	for _, event := range events {
		if event.Type != types.EventAgentTurnProgress {
			continue
		}
		if target.CallTurnID != "" {
			if event.CallTurnID != target.CallTurnID {
				continue
			}
		} else if event.TeamTurnID != target.TeamTurnID {
			continue
		}
		if id := payloadString(event.Payload, "checkpoint_id"); id != "" {
			checkpoint = id
		}
	}
	return checkpoint, checkpoint != ""
}

func teamOfTeamSessionID(teamSessionID string) string {
	parts := strings.Split(teamSessionID, ":")
	switch len(parts) {
	case 0, 1:
		return ""
	case 2:
		return parts[1]
	default:
		return parts[len(parts)-2]
	}
}

// markResumableIsolatedTasks marks an interrupted dispatched Team call as
// retryable when the durable task record can rebuild it: clicking continue
// resumes that Team in the same instance from its recorded progress instead of
// asking the entry team to guess what happened.
func (r *Runtime) markResumableIsolatedTasks(
	ctx context.Context,
	sessionID string,
	events []storage.SessionEvent,
	items []types.InterruptedExecution,
) {
	defs := r.definitions.Snapshot()
	for index := range items {
		if items[index].SafeToRetry {
			continue
		}
		// Resuming a dispatched Team still runs its calls around the
		// checkpoint, so a call that forbids replay fails there too. Leave
		// the retry withdrawn (markReplayBlocked's reason stays) instead of
		// promising one the resume path cannot finish.
		if callID, _ := replayBlocker(defs, items[index].TeamID); callID != "" {
			continue
		}
		if _, ok := r.resumableTeamSpec(ctx, sessionID, events, items[index]); ok {
			items[index].SafeToRetry = true
			items[index].RetryReason = ""
		}
	}
}

// resumeDispatchedTeam runs the rebuilt Team call and delivers its outcome to
// the caller as a tool result, then records the recovery as complete. Delivery
// goes through the same wake-up path a normally finished Team uses, so the
// caller summarizes the late answer for the user.
func (r *Runtime) resumeDispatchedTeam(
	ctx context.Context,
	sessionID string,
	spec types.TeamCallSpec,
	target types.InterruptedExecution,
	request types.RecoveryRequest,
) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		logging.Warn("durable recovery load session failed", map[string]any{
			"flow_session_id": sessionID,
			"error":           err.Error(),
		})
		return
	}
	plan, err := r.resolveTaskDispatch(ctx, sessionID, spec.TeamID, strings.TrimSpace(spec.TaskKey), spec.DispatchedBy)
	if err != nil {
		logging.Warn("durable recovery resolve task failed", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"task_key":        spec.TaskKey,
			"error":           err.Error(),
		})
		return
	}
	if !plan.created && !plan.authorization.ScopesEqual(spec.Authorization) {
		logging.Warn("durable recovery authorization mismatch", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"task_key":        spec.TaskKey,
		})
		return
	}
	work := activation{
		teamID:             spec.TeamID,
		callerTeam:         spec.CallerTeam,
		sessionSeq:         plan.sessionSeq,
		taskKey:            strings.TrimSpace(spec.TaskKey),
		taskContextID:      plan.taskContextID,
		taskDepth:          plan.depth,
		authorization:      plan.authorization,
		subscriptions:      spec.Subscriptions,
		dispatchedBy:       spec.DispatchedBy,
		dispatchCount:      plan.dispatchCount,
		reopenCount:        plan.reopenCount,
		reopened:           plan.reopened,
		resumeCallID:       spec.ResumeCallID,
		resumeCheckpointID: spec.ResumeCheckpointID,
		force:              true,
		attempt:            target.Attempt + 1,
		recoveryOf:         recoveryTargetID(target),
	}
	// A real Flow turn so the session is visibly running while the resumed
	// Team executes and a reader refreshing mid-recovery sees the same state.
	result, runErr := r.runTurnWithOrigin(ctx, r.definitions.Snapshot(), session,
		teamCallInputText(spec.Item), nil, []activation{work}, turnOriginMailbox, time.Time{}, nil, nil)
	if runErr != nil {
		logging.Warn("durable recovery retry failed", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"task_key":        spec.TaskKey,
			"error":           runErr.Error(),
		})
		return
	}
	outcome, ok := r.recoveryTurnOutcome(ctx, sessionID, result.Turn.ID, spec.TeamID)
	if !ok || outcome.Error != "" {
		reason := outcome.Error
		if !ok {
			reason = "recovery turn produced no team result"
		}
		logging.Warn("durable recovery retry failed", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"task_key":        spec.TaskKey,
			"error":           reason,
		})
		return
	}
	signal := TeamResultSignal{
		TaskID:     recoveryDeliveryID(target),
		TeamID:     spec.TeamID,
		CallerTeam: spec.CallerTeam,
		CallID:     spec.CallID,
		Status:     outcome.Status,
		Reply:      outcome.Reply,
		Records:    outcome.Records,
		Error:      outcome.Error,
		Failed:     outcome.Error != "",
	}
	if err := r.ResumeForToolResult(ctx, sessionID, signal); err != nil {
		logging.Warn("durable recovery delivery failed", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"task_key":        spec.TaskKey,
			"error":           err.Error(),
		})
		return
	}
	if err := r.appendRecoveryCompleted(ctx, sessionID, target, request); err != nil {
		logging.Warn("durable recovery completion could not be recorded", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         spec.TeamID,
			"error":           err.Error(),
		})
	}
}

// recoveryTurnOutcome reads the Team answer back from the terminal event of
// the recovery turn. The turn itself is intermediate (its reply is cleared
// from the flow-level event), so the Team's own result event is the record
// that still carries what the caller needs to hear.
func (r *Runtime) recoveryTurnOutcome(
	ctx context.Context,
	sessionID, flowTurnID, teamID string,
) (types.TeamCallOutcome, bool) {
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil || replay == nil {
		return types.TeamCallOutcome{}, false
	}
	for index := len(replay.Events) - 1; index >= 0; index-- {
		event := replay.Events[index]
		if event.Type != types.EventTeamTurnEnded || event.FlowTurnID != flowTurnID {
			continue
		}
		if teamID != "" && event.TeamID != teamID {
			continue
		}
		raw, ok := event.Payload["team_result"]
		if !ok {
			continue
		}
		var result types.TeamTurnResult
		if err := decodeValue(raw, &result); err != nil {
			continue
		}
		outcome := types.TeamCallOutcome{
			Status:        "done",
			Reply:         result.Reply,
			Error:         result.Error,
			TeamSessionID: event.TeamSessionID,
		}
		stopReason, _ := event.Payload["stop_reason"].(string)
		if stopReason == string(types.StopFailed) || stopReason == string(types.StopCancelled) {
			outcome.Status = "failed"
			if outcome.Error == "" {
				outcome.Error = "team execution failed"
			}
		}
		for _, record := range result.Records {
			if record.Name != "" {
				outcome.Records = append(outcome.Records, record.Name)
			}
		}
		return outcome, true
	}
	return types.TeamCallOutcome{}, false
}

func (r *Runtime) appendRecoveryCompleted(
	ctx context.Context,
	sessionID string,
	target types.InterruptedExecution,
	request types.RecoveryRequest,
) error {
	return r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventRecoveryCompleted,
			FlowSessionID: sessionID,
			FlowTurnID:    target.FlowTurnID,
			TeamID:        target.TeamID,
			TeamTurnID:    target.TeamTurnID,
			CallID:        target.CallID,
			CallTurnID:    target.CallTurnID,
			CallType:      target.CallType,
			Attempt:       target.Attempt + 1,
			RecoveryOf:    recoveryTargetID(target),
		},
		Payload: map[string]any{"request": request, "target": target},
	})
}

// validateDependencies checks the store's currently published tree. This is a
// startup/validation path rather than a turn path, so it takes its own
// snapshot instead of threading a turn's defs in: a caller asking "is the flow

// dispatchParamsArg reads the dispatch parameters a durable task recorded, for
// resuming the same dispatch after a restart.
func dispatchParamsArg(args map[string]any, key string) map[string]string {
	if typed, ok := args[key].(map[string]string); ok && len(typed) > 0 {
		out := make(map[string]string, len(typed))
		for name, value := range typed {
			out[name] = value
		}
		return out
	}
	raw, _ := args[key].(map[string]any)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for name, value := range raw {
		if text, ok := value.(string); ok {
			out[name] = text
			continue
		}
		out[name] = fmt.Sprintf("%v", value)
	}
	return out
}
