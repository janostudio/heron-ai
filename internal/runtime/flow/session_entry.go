package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (r *Runtime) Start(ctx context.Context, req types.StartFlowRequest) (types.FlowTurnResult, error) {
	done := trackTurn()
	defer done()

	if err := r.validateDependencies(req.FlowID); err != nil {
		return types.FlowTurnResult{}, err
	}
	// One FlowTurn resolves against one definitions tree (see Runtime.definitions).
	defs := r.definitions.Snapshot()
	if strings.TrimSpace(req.FlowID) == "" {
		req.FlowID = defs.Flow.ID
	}
	blocks, err := r.persistContextBlocks(ctx, req.ContextBlocks)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	session, createErr := r.createSession(ctx, req.FlowID)
	if createErr != nil {
		return types.FlowTurnResult{}, createErr
	}
	return r.runTurnWithContext(ctx, session, req.Input, blocks, "", "")
}

// CreateSession opens a session with no turn in it.
//
// The page needs a conversation to navigate into before the user has typed
// anything; creating it through the first turn would mean waiting for that turn
// (a dispatch can take minutes) with nothing on screen.
func (r *Runtime) CreateSession(ctx context.Context, flowID string) (types.FlowSession, error) {
	if err := r.validateDependencies(flowID); err != nil {
		return types.FlowSession{}, err
	}
	defs := r.definitions.Snapshot()
	if strings.TrimSpace(flowID) == "" {
		flowID = defs.Flow.ID
	}
	return r.createSession(ctx, flowID)
}

// createSession writes the creation event and returns the session. It starts
// nothing: the first turn is a separate step, whether it comes immediately
// (Start) or after the user types into the page.
func (r *Runtime) createSession(ctx context.Context, flowID string) (types.FlowSession, error) {
	return r.createSessionWithSource(ctx, flowID, "", "")
}

// CreateSessionWithSource 额外记录会话来源：调用方知道自己在什么入口上，
// 列表需要这个信息区别人跟谁的对话。
func (r *Runtime) CreateSessionWithSource(ctx context.Context, flowID, source, sourceRef string) (types.FlowSession, error) {
	return r.createSessionWithSource(ctx, flowID, source, sourceRef)
}

func (r *Runtime) createSessionWithSource(ctx context.Context, flowID, source, sourceRef string) (types.FlowSession, error) {
	now := time.Now().UTC()
	session := types.FlowSession{
		ID:        newID("fs"),
		FlowID:    flowID,
		Status:    types.SessionCreated,
		CreatedAt: now,
		UpdatedAt: now,
		Source:    source,
		SourceRef: sourceRef,
	}
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionCreated,
			FlowSessionID: session.ID,
		},
		Payload: map[string]any{"session": session},
	}); err != nil {
		return types.FlowSession{}, err
	}
	return session, nil
}

func (r *Runtime) HandleInput(ctx context.Context, sessionID string, input string) (types.FlowTurnResult, error) {
	return r.HandleInputWithContext(ctx, sessionID, input, nil)
}

func (r *Runtime) HandleInputWithContext(ctx context.Context, sessionID, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	return r.handleUserInput(ctx, sessionID, types.UserInput{Text: input, Blocks: blocks})
}

// SubmitInput accepts a message and returns before the turn runs. It is the
// asynchronous counterpart of HandleInput: the caller learns that the message
// was taken, and the turn's events arrive on the session stream like any other
// turn.
//
// The message is always queued. A session with a turn in flight drains the
// queue when that turn ends; an idle one has nothing to end, so the drain
// starts here. Both paths are the same one the synchronous entry point uses
// when it finds the session busy, which is what keeps a queued message from
// being handled two different ways depending on how it arrived.
func (r *Runtime) SubmitInput(ctx context.Context, sessionID, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	return r.submitUserInput(ctx, sessionID, types.UserInput{Text: input, Blocks: blocks})
}

// checkNewTurnAllowed rejects the states where accepting another message would
// strand it. Callers must have handled "a turn of this process is running"
// first: that case is resumable and must not be read as an unfinished
// execution, and only the caller knows whether the message should be queued.
//
// target is the Team the new message is aimed at. A Team still running in the
// background (or parked on a Tool) only holds back a message for that same
// Team: every other Team stays reachable, which is what lets a person activate
// one Team while another is working.
func (r *Runtime) checkNewTurnAllowed(ctx context.Context, session types.FlowSession, target string) error {
	// Completed is deliberately absent from the rejection list: it only
	// exists in sessions recorded before the lifecycle refactor, and those
	// legacy sessions stay continuable with the same session_id.
	//
	// Failed, cancelled and interrupted are absent for the same reason: they
	// describe an earlier turn (or an earlier process), never the conversation.
	// A new turn starts from the Flow entry team and rewrites the session status
	// to running, so continuing is safe; blocking here would make one bad turn
	// permanently end the conversation, which is not what the user sees — they
	// see that turn's error and then send the next message.
	if session.Status == types.SessionWaitingApproval {
		return fmt.Errorf("flow session %q is already %s", session.ID, session.Status)
	}
	// The recovery check comes before the waiting_tool one on purpose. A session
	// parked on a Tool whose task record is gone is still status waiting_tool,
	// but "resume the pending Tool task" is advice that cannot be followed: the
	// resume fails on the missing record. Reporting it as an unfinished
	// execution points at the one path that does work — recovery.
	if interrupted, err := r.RecoveryStatus(ctx, session.ID); err == nil && len(interrupted.Interrupted) > 0 {
		return fmt.Errorf("flow session %q cannot start a new turn: %w; use recovery status or undo the turn first",
			session.ID, types.ErrUnfinishedExecution)
	}
	// A Team parked on a Tool task is resumed through pendingTeamResume, not
	// through a fresh turn — so a new turn aimed at that Team would stack work
	// the resume path can never collect. A different Team has no such conflict:
	// its turn runs in parallel and the parked Team still resumes when its Tool
	// completes.
	if session.Status == types.SessionWaitingTool && r.teamAwaitingTool(ctx, session.ID, target) {
		return fmt.Errorf(
			"flow session %q is waiting for a Tool: resume the pending Tool task instead of starting a new turn",
			session.ID,
		)
	}
	return nil
}

// teamAwaitingTool reports whether target is one of the Teams parked on a Tool
// task in this session. A session status of waiting_tool is session-wide while
// the pause itself belongs to one Team.
func (r *Runtime) teamAwaitingTool(ctx context.Context, sessionID, target string) bool {
	if r.sessions == nil {
		return true
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return true
	}
	for _, pending := range pendingTeamResumes(replay.Events) {
		if target == "" || pending.TeamID == target {
			return true
		}
	}
	return false
}

func (r *Runtime) Resume(ctx context.Context, sessionID string, input string) (types.FlowTurnResult, error) {
	return r.ResumeWithContext(ctx, sessionID, input, nil)
}

func (r *Runtime) ResumeWithContext(ctx context.Context, sessionID, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	done := trackTurn()
	defer done()

	defer r.resumeLock(sessionID)()

	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	if session.Status == types.SessionWaitingApproval {
		return types.FlowTurnResult{}, fmt.Errorf("flow session %q is waiting for approval; approval resume is not configured", session.ID)
	}
	if session.Status == types.SessionRunning && r.isTurnRunning(sessionID) {
		return r.queueUserInput(ctx, session, types.UserInput{Text: input, Blocks: blocks})
	}
	if session.Status != types.SessionIdle &&
		session.Status != types.SessionWaitingTool {
		return types.FlowTurnResult{}, fmt.Errorf("flow session %q is not waiting for input or tool", session.ID)
	}
	if interrupted, err := r.RecoveryStatus(ctx, sessionID); err == nil && len(interrupted.Interrupted) > 0 {
		return types.FlowTurnResult{}, fmt.Errorf("flow session %q cannot resume: %w; use recovery status or undo the turn first",
			sessionID, types.ErrUnfinishedExecution)
	}
	persistedBlocks, err := r.persistContextBlocks(ctx, blocks)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	pending, ok := pendingAgentResume(replay.Events)
	pendingTeams := pendingTeamResumes(replay.Events)
	if len(pendingTeams) > 1 {
		// Several Teams are paused at once, which the single-resume path
		// cannot resolve without dropping one of them. Refuse rather than
		// silently resuming only the most recent.
		return types.FlowTurnResult{}, fmt.Errorf(
			"flow session %q has %d Teams paused (waiting for a Tool or approval); resume them individually",
			sessionID, len(pendingTeams),
		)
	}
	if len(pendingTeams) == 1 {
		pendingTeam := pendingTeams[0]
		if pendingTeam.FlowTurnID != "" {
			if ready, err := r.pendingTasksReady(ctx, pendingTeam.PendingToolTasks); err != nil {
				return types.FlowTurnResult{}, err
			} else if !ready {
				return types.FlowTurnResult{
					Session:          session,
					PendingToolTasks: pendingTeam.PendingToolTasks,
					Turn: types.FlowTurn{
						FlowSessionID: session.ID,
						StopReason:    types.StopEndTurn,
						Awaiting:      types.AwaitingTool,
					},
				}, nil
			}
		}
		resumeResults := make(map[string]types.CallResult)
		for callID, callResult := range pendingTeam.CallResults {
			if callResult.Status == types.TurnCompleted {
				resumeResults[callID] = callResult
			}
		}
		resumeCalls := make(map[string]types.TeamCallResume, len(pendingTeam.PendingToolTasks))
		for _, pendingTask := range pendingTeam.PendingToolTasks {
			resumeCalls[pendingTask.CallID] = types.TeamCallResume{
				CallTurnID:   pendingTask.CallTurnID,
				CheckpointID: pendingTask.CheckpointID,
				TaskID:       pendingTask.TaskID,
			}
		}
		return r.runTurnWithOrigin(ctx, r.definitions.Snapshot(), session, input, persistedBlocks, []activation{{
			teamID:        pendingTeam.TeamID,
			callerTeam:    pendingTeam.CallerTeam,
			force:         true,
			attempt:       pendingTeam.Attempt + 1,
			resumeResults: resumeResults,
			resumeCalls:   resumeCalls,
		}}, turnOriginResume, time.Time{}, nil, nil)
	}
	if !ok {
		return r.runTurnWithContext(ctx, session, input, persistedBlocks, "", "")
	}
	return r.runTurnWithOrigin(ctx, r.definitions.Snapshot(), session, input, persistedBlocks, []activation{{
		teamID:             pending.TeamID,
		callerTeam:         pending.CallerTeam,
		force:              true,
		attempt:            pending.Attempt + 1,
		resumeCallID:       pending.CallID,
		resumeCheckpointID: pending.CheckpointID,
		resumeInput:        input,
		resumeCallTurnID:   pending.CallTurnID,
		resumeTaskID:       pending.TaskID,
	}}, turnOriginResume, time.Time{}, nil, nil)
}

func (r *Runtime) ResumeApproval(ctx context.Context, sessionID, approvalID string, approved bool, reason string) (types.FlowTurnResult, error) {
	return r.ResumeApprovalWithResponse(ctx, sessionID, types.HITLResponse{
		RequestID: approvalID,
		Approved:  approved,
		Reason:    reason,
		Channel:   "http",
	})
}

// ResumeApprovalWithResponse is the auditable approval entry point. Approval
// requests are durable and intentionally never expire; callers decide in
// order by passing the request ID found in the latest waiting state.
func (r *Runtime) ResumeApprovalWithResponse(ctx context.Context, sessionID string, decision types.HITLResponse) (types.FlowTurnResult, error) {
	defer r.resumeLock(sessionID)()

	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	if session.Status != types.SessionWaitingApproval {
		return types.FlowTurnResult{}, fmt.Errorf("flow session %q is not waiting for approval", sessionID)
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	pendingTeams := pendingTeamResumes(replay.Events)
	if len(pendingTeams) == 0 {
		return types.FlowTurnResult{}, fmt.Errorf("flow session %q has no pending approval", sessionID)
	}
	// An approval is addressed by RequestID, so the set is narrowed to the Team
	// that owns the requested approval rather than taking whichever paused
	// first.
	pending, ok := pendingTeamForApproval(pendingTeams, decision.RequestID)
	if !ok {
		return types.FlowTurnResult{}, fmt.Errorf("approval %q is not pending in this session", decision.RequestID)
	}
	for callID, callResult := range pending.CallResults {
		if callResult.Status != types.TurnWaitingApproval ||
			callResult.PendingApproval == nil ||
			callResult.PendingApproval.RequestID != decision.RequestID {
			continue
		}
		resumeResults := make(map[string]types.CallResult)
		for siblingID, sibling := range pending.CallResults {
			if siblingID != callID && sibling.Status == types.TurnCompleted {
				resumeResults[siblingID] = sibling
			}
		}
		if decision.DecidedAt.IsZero() {
			decision.DecidedAt = time.Now().UTC()
		}
		return r.runTurnWithActivations(ctx, session, "", []activation{{
			teamID:             pending.TeamID,
			callerTeam:         pending.CallerTeam,
			force:              true,
			attempt:            pending.Attempt + 1,
			resumeCallID:       callID,
			resumeCheckpointID: callResult.CheckpointID,
			resumeCallTurnID:   callResult.CallTurnID,
			resumeApprovalID:   decision.RequestID,
			resumeApproval:     &decision,
			resumeResults:      resumeResults,
			resumeCalls: map[string]types.TeamCallResume{
				callID: {
					CallTurnID:   callResult.CallTurnID,
					CheckpointID: callResult.CheckpointID,
					ApprovalID:   decision.RequestID,
					Approval:     &decision,
				},
			},
		}})
	}
	return types.FlowTurnResult{}, fmt.Errorf("approval %q is not pending in flow session %q", decision.RequestID, sessionID)
}

func (r *Runtime) pendingTasksReady(ctx context.Context, pending []types.PendingToolTask) (bool, error) {
	if len(pending) == 0 {
		return true, nil
	}
	if r.tasks == nil {
		return false, errors.New("tool task store is not configured")
	}
	for _, item := range pending {
		if item.TaskID == "" {
			return false, fmt.Errorf("pending Tool task for call %q has no task id", item.CallID)
		}
		task, err := r.tasks.Load(ctx, item.TaskID)
		if err != nil {
			return false, err
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			return false, nil
		}
	}
	return true, nil
}

func (r *Runtime) RecoveryStatus(ctx context.Context, sessionID string) (types.RecoveryStatus, error) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.RecoveryStatus{}, err
	}
	/* A turn or background Team this process is running is not an
	 * interruption: its started event has no completion yet simply because it
	 * has not finished. Without this, the moment after a recovery was accepted
	 * the session reported itself as interrupted again — the new turn's own
	 * start looked like a second leftover — and the page kept offering "继续"
	 * over a turn that was running fine. */
	if running := r.SessionBusy(ctx, sessionID); running {
		if session.Status == types.SessionIdle || session.Status == types.SessionCreated {
			session.Status = types.SessionRunning
		}
		return types.RecoveryStatus{Session: session, Running: true}, nil
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.RecoveryStatus{}, err
	}
	session, interrupted, history := r.foldRecovery(ctx, sessionID, replay.LastSeq, replay.Events, session)
	return types.RecoveryStatus{
		Session:         session,
		Interrupted:     interrupted,
		RecoveryHistory: history,
	}, nil
}

// foldRecovery is the recovery derivation shared by RecoveryStatus and the
// status-only queries: it reports the interrupted executions and rewrites the
// session status to interrupted when there is any. Both entry points run this
// same function so the session row they answer cannot drift apart.
func (r *Runtime) foldRecovery(
	ctx context.Context,
	sessionID string,
	lastSeq int64,
	events []storage.SessionEvent,
	session types.FlowSession,
) (types.FlowSession, []types.InterruptedExecution, []types.RecoveryEvent) {
	return r.foldRecoverySnapshot(ctx, sessionID, lastSeq, events, session, nil)
}

// foldRecoverySnapshot is foldRecovery over a task snapshot the caller already
// read: the batch recovery fold passes one so a list of sessions does not
// read the durable task store once per session. A nil snapshot keeps the
// single-session reads exactly as foldRecovery had them.
func (r *Runtime) foldRecoverySnapshot(
	ctx context.Context,
	sessionID string,
	lastSeq int64,
	events []storage.SessionEvent,
	session types.FlowSession,
	snapshot *toolTaskSnapshot,
) (types.FlowSession, []types.InterruptedExecution, []types.RecoveryEvent) {
	interrupted := interruptedExecutions(events, r.liveIndexFor(sessionID))
	// A Team parked on a Tool whose task record is gone is not covered by the
	// check above: that check treats every waiting turn as resumable, which is
	// right until the thing it is waiting for no longer exists. Left out, such a
	// session has no path at all — Resume fails with "task not found",
	// HandleInput refuses a session waiting on a Tool, and Recover reports
	// nothing to recover.
	interrupted = append(interrupted, r.orphanedWaitingExecutionsSnapshot(ctx, sessionID, lastSeq, events, snapshot)...)
	sortInterrupted(interrupted)
	r.markResumableIsolatedTasksSnapshot(ctx, sessionID, events, interrupted, snapshot)
	/* A progress checkpoint is a resume point that re-runs nothing: the turn
	 * continues from where the tools left it. The replay policy that withdraws
	 * "safe to retry" guards a whole-turn retry, which is a different thing. */
	if progress, ok := pendingProgressResume(events); ok {
		for index := range interrupted {
			if interrupted[index].FlowTurnID != progress.FlowTurnID {
				continue
			}
			interrupted[index].SafeToRetry = true
			interrupted[index].RetryReason = ""
		}
	}
	// Applied last: the resume shortcuts above only change how the turn is
	// restarted, and both still run the Team's calls around the checkpoint.
	// A Team with a call that forbids replay stays withdrawn.
	r.markReplayBlocked(r.definitions.Snapshot(), interrupted)
	history := recoveryHistory(events)
	if len(interrupted) > 0 &&
		session.Status != types.SessionCompleted &&
		session.Status != types.SessionFailed &&
		session.Status != types.SessionCancelled {
		session.Status = types.SessionInterrupted
	}
	return session, interrupted, history
}

func (r *Runtime) Recover(ctx context.Context, sessionID string, req types.RecoveryRequest) (types.FlowTurnResult, error) {
	status, err := r.RecoveryStatus(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	if req.Action == types.RecoveryInspect {
		return types.FlowTurnResult{
			Session: status.Session,
			Error:   recoverySummary(status.Interrupted),
		}, nil
	}
	if req.Action != types.RecoveryWait &&
		req.Action != types.RecoveryCoordinate &&
		req.Action != types.RecoveryRetry {
		return types.FlowTurnResult{}, fmt.Errorf("unsupported recovery action %q", req.Action)
	}
	if len(status.Interrupted) == 0 {
		return types.FlowTurnResult{Session: status.Session}, nil
	}

	target, err := selectInterrupted(status.Interrupted, req.TargetTurnID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventRecoveryRequested,
			FlowSessionID: sessionID,
			TeamID:        target.TeamID,
			TeamTurnID:    target.TeamTurnID,
			CallID:        target.CallID,
			CallTurnID:    target.CallTurnID,
			Attempt:       target.Attempt + 1,
			RecoveryOf:    recoveryTargetID(target),
		},
		Payload: map[string]any{"request": req, "target": target},
	}); err != nil {
		return types.FlowTurnResult{}, err
	}

	switch req.Action {
	case types.RecoveryWait:
		session, err := r.loadSession(ctx, sessionID)
		if err != nil {
			return types.FlowTurnResult{}, err
		}
		session.Status = types.SessionInterrupted
		session.UpdatedAt = time.Now().UTC()
		if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowSessionUpdated,
				FlowSessionID: sessionID,
			},
			Payload: map[string]any{"session": session},
		}); err != nil {
			return types.FlowTurnResult{}, err
		}
		return types.FlowTurnResult{Session: session, Error: target.RetryReason}, nil
	case types.RecoveryCoordinate:
		// The entry team comes from the Flow, not from the interrupted turn: a
		// FlowTurn started by a wake-up carries no TeamID, and refusing it here
		// left that kind of interruption with no recovery action that works.
		// Snapshot once here so the entry team this activation names and the
		// tree the turn resolves against come from the same generation.
		defs := r.definitions.Snapshot()
		result, runErr := r.runTurnWithActivationsAndContext(ctx, defs, status.Session, recoveryInput(req, target), nil, []activation{{
			teamID:     defs.Flow.EntryTeamID,
			callerTeam: target.CallerTeam,
			force:      true,
			attempt:    target.Attempt + 1,
			recoveryOf: recoveryTargetID(target),
		}})
		if runErr != nil {
			return result, runErr
		}
		return result, r.appendRecoveryCompleted(ctx, sessionID, target, req)
	case types.RecoveryRetry:
		if !req.AllowSideEffectReplay {
			return types.FlowTurnResult{}, fmt.Errorf("retry requires allow_side_effect_replay=true; replay may repeat workspace or external side effects")
		}
		if target.TeamID == "" {
			return types.FlowTurnResult{}, fmt.Errorf("interrupted %s cannot be retried because no Team was recorded", target.Kind)
		}
		/* A dispatched Task has a durable record to rebuild from: resuming it
		 * on the same instance and task_key is what keeps the work done so far
		 * instead of asking the entry team to reconstruct it from a message.
		 * Handled before the replay-policy check because resuming continues the
		 * recorded conversation rather than replaying completed calls. */
		/* Refused here rather than inside the turn: the retry runs on the
		 * lifecycle context and its failure is only logged, so a definition
		 * that forbids replay would leave the reader with a button that does
		 * nothing. The snapshot taken for this check is the one the turn runs
		 * against, so a reload in between cannot make the two disagree.
		 *
		 * Checked before the durable-resume shortcut below: resuming a
		 * dispatched Team still runs the Team's calls around the checkpoint,
		 * so a call that forbids replay fails the same way there. Refusing up
		 * front keeps an accepted retry from dying a second later. */
		defs := r.definitions.Snapshot()
		if callID, policy := replayBlocker(defs, target.TeamID); callID != "" {
			return types.FlowTurnResult{}, fmt.Errorf("%w: %s",
				types.ErrReplayBlocked, replayBlockedReason(target.TeamID, callID, policy))
		}
		if replay, replayErr := r.sessions.Replay(ctx, sessionID); replayErr == nil && replay != nil {
			if spec, resumable := r.resumableTeamSpec(ctx, sessionID, replay.Events, target); resumable {
				base := r.lifecycle
				if base == nil {
					base = context.Background()
				}
				session := status.Session
				targetRef := target
				request := req
				go r.resumeDispatchedTeam(base, sessionID, spec, targetRef, request)
				return types.FlowTurnResult{Session: session}, nil
			}
		}
		/* A recovery is a turn: it runs for minutes and the reader watches it on
		 * the session stream, not on this response. Running it on the request
		 * context meant a reload — or a client that gave up waiting — cancelled
		 * the very thing it had just asked for. The lifecycle context keeps it
		 * alive past the request, the same way SubmitInput does for a message. */
		base := r.lifecycle
		if base == nil {
			base = context.Background()
		}
		session := status.Session
		input := recoveryInput(req, target)
		work := activation{
			teamID:     target.TeamID,
			callerTeam: target.CallerTeam,
			force:      true,
			attempt:    target.Attempt + 1,
			recoveryOf: recoveryTargetID(target),
		}
		targetRef := target
		go func() {
			result, runErr := r.runTurnWithActivationsAndContext(base, defs, session, input, nil, []activation{work})
			if runErr != nil {
				r.closeTerminalRecovery(base, session.ID, targetRef, req, runErr.Error())
				logging.Warn("recovery retry failed", map[string]any{"session": session.ID, "error": runErr.Error()})
				return
			}
			_ = result
			if err := r.appendRecoveryCompleted(base, session.ID, targetRef, req); err != nil {
				logging.Warn("recovery completion could not be recorded", map[string]any{"session": session.ID, "error": err.Error()})
			}
		}()
		return types.FlowTurnResult{Session: session}, nil
	default:
		return types.FlowTurnResult{}, fmt.Errorf("unsupported recovery action %q", req.Action)
	}
}

func (r *Runtime) Cancel(ctx context.Context, sessionID string) error {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.Status == types.SessionCompleted ||
		session.Status == types.SessionFailed {
		return nil
	}
	if session.Status != types.SessionCancelled {
		session.Status = types.SessionCancelled
		session.UpdatedAt = time.Now().UTC()
		if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowSessionUpdated,
				FlowSessionID: session.ID,
			},
			Payload: map[string]any{"session": session},
		}); err != nil {
			return err
		}
		// Stop the work, not just the label. The turn's own finishTurn writes the
		// terminal event with the cancelled status.
		r.cancelRunningTurn(sessionID)
		// A dispatched Team outlives the turn that started it and runs on a context
		// of its own, so cancelling the turn does not reach it. This is what stops
		// those; without it the child keeps working after the user asked it to stop.
		if stopped := r.cancelSessionWork(sessionID); stopped > 0 {
			logging.Info("cancelled background work for session", map[string]any{
				"flow_session_id": sessionID,
				"executions":      stopped,
			})
		}
		// A durable Tool task is a third kind of work: not the turn, not a
		// dispatched Team, but a queued or running task owned by the Agent layer
		// and running on its own context. Cancelling the session has to reach it by
		// id, or the child keeps calling models and writing files after the user
		// asked everything to stop.
		if stopped := r.cancelSessionTasks(ctx, sessionID); stopped > 0 {
			logging.Info("cancelled durable Tool tasks for session", map[string]any{
				"flow_session_id": sessionID,
				"tasks":           stopped,
			})
		}
	}
	// Cancelling is also the reader walking away from executions that were left
	// unfinished: without a closing marker every later turn keeps reporting
	// them as interrupted and refuses the next message.
	if err := r.abandonInterruptedExecutions(ctx, sessionID); err != nil {
		logging.Warn("abandon interrupted executions failed", map[string]any{
			"flow_session_id": sessionID,
			"error":           err.Error(),
		})
	}
	return nil
}

// cancelSessionTasks stops the durable Tool tasks a session still owns and
// reports how many were cancelled.
//
// Only queued and running tasks are touched: a finished task has nothing left
// to stop, and re-cancelling it would rewrite a result that already landed.
// The store listing is unfiltered — there is no per-session index — so this
// walks it, which is acceptable for a call made once per cancellation.
func (r *Runtime) cancelSessionTasks(ctx context.Context, sessionID string) int {
	if r.taskControl == nil || r.tasks == nil {
		return 0
	}
	// Cancelling a task writes its state, so the write must survive a caller
	// whose request context is already gone.
	writeCtx := writeEvenIfCancelled(ctx)
	tasks, err := r.tasks.List(writeCtx)
	if err != nil {
		logging.Error("list Tool tasks to cancel", map[string]any{
			"flow_session_id": sessionID,
			"error":           err.Error(),
		})
		return 0
	}
	cancelled := 0
	for _, task := range tasks {
		if task.FlowSessionID != sessionID {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if cancelErr := r.taskControl.Cancel(writeCtx, task.ID); cancelErr != nil {
			logging.Error("cancel Tool task on session cancel", map[string]any{
				"flow_session_id": sessionID,
				"task_id":         task.ID,
				"error":           cancelErr.Error(),
			})
			continue
		}
		cancelled++
	}
	return cancelled
}

func (r *Runtime) Status(ctx context.Context, sessionID string) (types.FlowSession, error) {
	status, err := r.RecoveryStatus(ctx, sessionID)
	if err != nil {
		return types.FlowSession{}, err
	}
	return status.Session, nil
}

// SessionStatus answers the session row without returning the recovery lists:
// the session row it produces is the one Status produces, including the
// interrupted fold, and it skips the recovery payload (interrupted executions
// and recovery history) that only RecoveryStatus callers read.
func (r *Runtime) SessionStatus(ctx context.Context, sessionID string) (types.FlowSession, error) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowSession{}, err
	}
	if running := r.SessionBusy(ctx, sessionID); running {
		if session.Status == types.SessionIdle || session.Status == types.SessionCreated {
			session.Status = types.SessionRunning
		}
		return session, nil
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.FlowSession{}, err
	}
	session, _, _ = r.foldRecovery(ctx, sessionID, replay.LastSeq, replay.Events, session)
	return session, nil
}

// runTurnWithContext starts a turn under the definitions currently published.
// Every other turn entry point funnels through
// runTurnWithActivationsAndContext, which is where the snapshot is taken, so
// the tree is read exactly once per turn and every routing decision inside
// that turn comes from the same generation.
