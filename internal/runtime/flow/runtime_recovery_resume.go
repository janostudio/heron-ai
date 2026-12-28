package flow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (r *Runtime) resumableTeamSpec(
	ctx context.Context,
	sessionID string,
	events []storage.SessionEvent,
	target types.InterruptedExecution,
) (types.TeamCallSpec, bool) {
	return r.resumableTeamSpecSnapshot(ctx, sessionID, events, target, nil)
}

// resumableTeamSpecSnapshot is resumableTeamSpec over a task snapshot: a nil
// snapshot reads the store directly, a shared one answers the batch without
// one task scan per session.
func (r *Runtime) resumableTeamSpecSnapshot(
	ctx context.Context,
	sessionID string,
	events []storage.SessionEvent,
	target types.InterruptedExecution,
	snapshot *toolTaskSnapshot,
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
	tasks, err := r.listTasks(ctx, snapshot)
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
func (r *Runtime) markResumableIsolatedTasksSnapshot(
	ctx context.Context,
	sessionID string,
	events []storage.SessionEvent,
	items []types.InterruptedExecution,
	snapshot *toolTaskSnapshot,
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
		if _, ok := r.resumableTeamSpecSnapshot(ctx, sessionID, events, items[index], snapshot); ok {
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
		r.closeTerminalRecovery(ctx, sessionID, target, request, runErr.Error())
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
		r.closeTerminalRecovery(ctx, sessionID, target, request, reason)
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
	if spec.DispatchedBy != nil {
		signal.CallerSessionID = spec.DispatchedBy.TeamSessionID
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
		if _, ok := event.Payload["team_result"]; !ok {
			continue
		}
		var result types.TeamTurnResult
		if err := decodePayloadValue(event, "team_result", &result); err != nil {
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

// terminalRecoveryError reports a retry failure no later attempt can fix: the
// checkpoint belongs to a definition that no longer exists, so retrying the
// same target fails identically forever.
func terminalRecoveryError(message string) bool {
	return strings.Contains(message, "cannot be resumed") && strings.Contains(message, "checkpoint")
}

// closeTerminalRecovery closes a target whose retry failed for good. Without
// it the target stays in the interrupted list and every /recovery call retries
// it again, each attempt producing another failure and wake-up.
func (r *Runtime) closeTerminalRecovery(ctx context.Context, sessionID string, target types.InterruptedExecution, request types.RecoveryRequest, reason string) {
	if !terminalRecoveryError(reason) {
		return
	}
	if err := r.appendRecoveryFailed(ctx, sessionID, target, request, reason); err != nil {
		logging.Warn("recovery terminal failure could not be recorded", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         target.TeamID,
			"error":           err.Error(),
		})
	}
}

func (r *Runtime) appendRecoveryFailed(ctx context.Context, sessionID string, target types.InterruptedExecution, request types.RecoveryRequest, reason string) error {
	return r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventRecoveryFailed,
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
		Payload: map[string]any{"request": request, "target": target, "error": reason},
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
