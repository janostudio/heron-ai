package flow

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (r *Runtime) executeTeamTurn(
	ctx context.Context,
	defs *types.Definitions,
	session types.FlowSession,
	flowTurn types.FlowTurn,
	current activation,
	input string,
	records []types.SharedRecord,
	scopeSince time.Time,
	blocks []types.ContextBlock,
) (teamExecution, error) {
	execution := teamExecution{activation: current}
	// The slot reserved by the ceiling check is held until the instance's
	// created event is written (or this function returns early), so
	// active + pending never exceeds the ceiling.
	if current.taskSlot != nil {
		defer current.taskSlot.Release()
	}

	binding, ok := defs.Flow.Teams[current.teamID]
	if !ok {
		return execution, fmt.Errorf("team %q is not configured in flow", current.teamID)
	}
	execution.binding = binding

	team, ok := defs.Teams[binding.TeamID]
	if !ok {
		return execution, fmt.Errorf("team definition %q not found", binding.TeamID)
	}

	lifecycle := binding.EffectiveLifecycle()
	if lifecycle.IsIsolated() && current.sessionSeq <= 0 {
		return execution, fmt.Errorf(
			"team %q uses lifecycle isolated; dispatch it with the Team tool and a task_key — route activation cannot own an isolated instance",
			current.teamID)
	}
	if !lifecycle.IsIsolated() && current.sessionSeq > 0 {
		return execution, fmt.Errorf(
			"team %q is shared but the activation carried instance %d",
			current.teamID, current.sessionSeq)
	}
	teamSession := types.TeamSession{
		ID:               teamSessionID(session.ID, current.teamID, current.sessionSeq),
		FlowSessionID:    session.ID,
		TeamID:           current.teamID,
		TeamDefinitionID: binding.TeamID,
		SessionSeq:       current.sessionSeq,
		Lifecycle:        lifecycle,
		DispatchedBy:     current.dispatchedBy,
		TaskKey:          current.taskKey,
		TaskContextID:    current.taskContextID,
		TaskDepth:        current.taskDepth,
		Authorization:    current.authorization,
		Subscriptions:    current.subscriptions,
		DispatchCount:    current.dispatchCount,
		ReopenCount:      current.reopenCount,
		Status:           types.SessionRunning,
		CreatedAt:        session.CreatedAt,
		UpdatedAt:        time.Now().UTC(),
	}
	if lifecycle.IsIsolated() && teamSession.TaskContextID == "" {
		// A dispatched task roots its own task context; descendants inherit it.
		teamSession.TaskContextID = teamSession.ID
	}
	execution.session = teamSession
	teamTurn := types.TeamTurn{
		ID:            newID("tt"),
		FlowTurnID:    flowTurn.ID,
		TeamSessionID: teamSession.ID,
		TeamID:        current.teamID,
		Attempt:       current.attempt,
		RecoveryOf:    current.recoveryOf,
		CallerTeam:    current.callerTeam,
		StartedAt:     time.Now().UTC(),
	}

	if err := r.appendTeamStartedEvents(ctx, session.ID, flowTurn, teamSession, teamTurn, team); err != nil {
		return execution, err
	}
	// The instance is active in the event stream now: release the reservation
	// so the next dispatch counts this instance through activeTaskCount
	// instead of through the pending slot.
	current.taskSlot.Release()
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnStarted,
			FlowSessionID: session.ID,
			FlowTurnID:    flowTurn.ID,
			TeamSessionID: teamSession.ID,
			TeamTurnID:    teamTurn.ID,
			TeamID:        teamTurn.TeamID,
			Attempt:       teamTurn.Attempt,
			RecoveryOf:    teamTurn.RecoveryOf,
		},
		Payload: map[string]any{
			"team_turn": teamTurn,
			"input":     teamInput(input, binding.Inputs),
		},
	}); err != nil {
		return execution, err
	}

	teamRecords := selectFlowRecordsForBinding(records, binding, scopeSince, teamSession.TaskContextID, flowTurn.ID, sameTaskSessionsFromContext(ctx))
	teamRecords = withCarriedRecords(teamRecords, current.carriedRecords)
	// Record the hand-off before the Team runs: the consumer is what a display
	// layer needs to draw "B → A" without repeating B's content. Writing it here
	// (not in the Team) keeps the edge a Flow fact — the Team only knows it
	// received records.
	for _, record := range teamRecords {
		if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventSharedRecordConsumed,
				FlowSessionID: session.ID,
				FlowTurnID:    flowTurn.ID,
				TeamSessionID: teamSession.ID,
				TeamTurnID:    teamTurn.ID,
				TeamID:        binding.ID,
			},
			Payload: map[string]any{"record": record, "consumer_team": binding.ID},
		}); err != nil {
			return execution, err
		}
	}
	// The caller's outstanding tasks ride along as an injected block: it is
	// rebuilt every turn and sits in the part of the context compaction
	// protects, so a conversation that has been summarised away still knows
	// which tasks are outstanding and which owe a summary.
	//
	// The turn's origin travels with it. A session runs several turns per user
	// message, and every wake-up carries the same input text, so without this
	// the model has to infer "did the user speak again?" from whether someone
	// reported back. A wrong guess re-dispatches work already in flight.
	//
	// A fresh slice, not append: blocks belongs to the enclosing turn and must
	// not grow a block for every Team it reaches.
	teamBlocks := append([]types.ContextBlock(nil), blocks...)
	if origin := turnOriginText(flowTurn.Origin); origin != "" {
		teamBlocks = append(teamBlocks, types.ContextBlock{
			Kind: types.ContextBlockTurnOrigin, Text: turnOriginWithTrigger(origin, current.trigger), Source: "harness",
			Stability: "dynamic", Priority: 60, Compressible: false,
		})
	}
	teamBlocks = append(teamBlocks, types.ContextBlock{
		Kind: types.ContextBlockSessionEnv, Text: sessionEnvironmentText(session.ID, teamSession.ID, teamSession.TaskKey), Source: "harness",
		Stability: "dynamic", Priority: 55, Compressible: false,
	})
	if files := r.ReadFilesLedger(ctx, session.ID, teamSession.ID); files != "" {
		teamBlocks = append(teamBlocks, types.ContextBlock{
			Kind: types.ContextBlockReadFiles, Text: files, Source: "harness",
			Stability: "dynamic", Priority: 58, Compressible: false,
		})
	}
	if ledger := r.TaskLedger(ctx, session.ID, teamSession.ID); ledger != "" {
		teamBlocks = append(teamBlocks, types.ContextBlock{
			Kind: types.ContextBlockTaskLedger, Text: ledger, Source: "harness",
			Stability: "dynamic", Priority: 70, Compressible: false,
		})
	}
	if continuable := r.ContinuableTasks(ctx, session.ID, teamSession.ID); continuable != "" {
		teamBlocks = append(teamBlocks, types.ContextBlock{
			Kind: types.ContextBlockContinuableTasks, Text: continuable, Source: "harness",
			Stability: "dynamic", Priority: 65, Compressible: false,
		})
	}
	teamResult, runErr := r.teams.Run(types.WithRecordScopeSince(ctx, scopeSince), types.TeamTurnRequest{
		FlowSession:        session,
		FlowTurn:           flowTurn,
		TeamSession:        teamSession,
		TeamTurn:           teamTurn,
		Binding:            binding,
		Team:               team,
		AllowedTeams:       effectiveAllowedTeams(defs.Flow, binding.ID),
		CarriedRecords:     current.carriedRecords,
		Input:              teamInput(input, binding.Inputs),
		ContextBlocks:      teamBlocks,
		Records:            teamRecords,
		DispatchParams:     current.dispatchParams,
		Limits:             r.effectiveLimits(defs),
		ResumeCallID:       current.resumeCallID,
		ResumeCheckpointID: current.resumeCheckpointID,
		ResumeInput:        current.resumeInput,
		ResumeCallTurnID:   current.resumeCallTurnID,
		ResumeTaskID:       current.resumeTaskID,
		ResumeApprovalID:   current.resumeApprovalID,
		ResumeApproval:     current.resumeApproval,
		ResumeResults:      current.resumeResults,
		ResumeCalls:        current.resumeCalls,
		Steering:           r.steeringSourceFor(ctx, session, flowTurn.ID, current.teamID),
	})
	if runErr != nil {
		logging.ErrorUnlessCancelled(runErr, "team run failed", map[string]any{
			"flow_session_id": session.ID,
			"flow_turn_id":    flowTurn.ID,
			"team_id":         current.teamID,
			"team_turn_id":    teamTurn.ID,
		})
		teamResult.Error = runErr.Error()
		teamResult.Turn.StopReason = types.StopFailed
	}

	// A failed Agent/Call makes its containing Team fail. Escalate that
	// failure to the Team that activated it exactly once; this is not an
	// automatic replay request. That Team can aggregate the failure with its
	// sibling Teams' results and decide what to do. A Team nobody activated
	// (the entry) has nobody to escalate to, so its failure ends the FlowTurn.
	teamFailed := runErr != nil ||
		teamResult.Error != "" ||
		teamResult.Turn.StopReason == types.StopFailed ||
		(teamResult.Next != nil && teamResult.Next.Action == types.NextFail)
	if teamFailed {
		reason := strings.TrimSpace(teamResult.Error)
		if reason == "" && teamResult.Next != nil {
			reason = strings.TrimSpace(teamResult.Next.Reason)
		}
		if reason == "" {
			reason = "team execution failed"
		}
		if teamResult.Error == "" {
			teamResult.Error = reason
		}
		if current.activator == "" {
			teamResult.Next = &types.Route{Action: types.NextFail, Reason: reason}
		} else {
			teamResult.Next = &types.Route{Action: types.NextCoordinate, Reason: reason}
		}
		teamResult.Turn.StopReason = types.StopFailed
	}

	next := teamResult.Next
	if next == nil {
		next = &types.Route{Action: types.NextProceed}
	}
	if next.Action == types.NextProceed &&
		binding.OnProceed != nil &&
		binding.OnProceed.Action != "" &&
		binding.OnProceed.Action != types.NextProceed {
		next = binding.OnProceed
	}
	now := time.Now().UTC()
	// Capture the Team runtime's turn status before replacing the TeamTurn
	// record below: the flow layer owns the record, but only the Team knows
	// whether it paused mid-execution (for example through the
	// AskUserQuestion Tool).
	// The Team runtime owns the terminal pair; the flow layer keeps its record
	// (IDs, attempt, timestamps) but must not drop that pair when it swaps in
	// the turn it created.
	teamStopReason, teamAwaiting := teamResult.Turn.StopReason, teamResult.Turn.Awaiting
	teamResult.Next = next
	teamResult.Turn = teamTurn
	teamResult.Turn.Next = next
	teamResult.Turn.StopReason = teamStopReason
	teamResult.Turn.Awaiting = teamAwaiting
	if teamFailed || teamResult.Error != "" {
		teamResult.Turn.StopReason = types.StopFailed
	} else if next.Action == types.NextWaitApproval {
		teamResult.Turn.Awaiting = types.AwaitingApproval
	} else if next.Action == types.NextWaitTool {
		teamResult.Turn.Awaiting = types.AwaitingTool
	}
	teamResult.Turn.RecordIDs = recordIDs(teamResult.Records)
	teamResult.Turn.FinishedAt = &now

	// A Team that finishes its turn while a call it dispatched is still running
	// has not concluded anything: the reply is a progress line ("handed it on,
	// waiting for the answer"). Publishing that as an active record is what let
	// "正在取证" travel as the current state two minutes after the work behind it
	// died (fs_xxx). The record is marked pending so no consumer
	// reads it as an answer, and resumeToolResult settles the same record when
	// the call behind it returns.
	//
	// The unit is the call, not the Team: a Team with two calls has two records,
	// and only the call that dispatched is a progress line. Downgrading every
	// record of the turn would throw away a sibling call's finished conclusion.
	pendingCalls := r.pendingCallIDs(ctx, session.ID, teamTurn.TeamID)

	// Written back through the index, not the range copy: the same slice is
	// appended to allRecords below, and the rest of this turn reads it. A copy
	// would leave the in-memory record active while the published one says
	// pending — the exact divergence that lets a progress line be consumed in
	// the turn that produced it.
	for index := range teamResult.Records {
		record := &teamResult.Records[index]
		if record.Kind == "agent_result" && record.Status == types.RecordActive &&
			callIsPending(pendingCalls, record.Producer.CallID) {
			record.Status = types.RecordPending
		}
		// A Team that ran as a sub-task produces its records for the conversation
		// that dispatched it. Its own scope says "team", so the caller's follow-up
		// turn — which reads flow scope and matches `flow_records` by name — would
		// find nothing, and no session.record.consumed edge would ever be written
		// (A→B fixture, 2026-10-28: caller declared flow_records: [WorkerReport],
		// received zero records, produced zero consumed events). Publish a
		// flow-scope copy so the hand-off is a Flow fact; the event below keeps
		// the record exactly as it was produced.
		publishScope := record.Scope
		if publishScope != types.RecordScopeFlow && teamTurn.CallerTeam != "" {
			publishScope = types.RecordScopeFlow
		}
		if publishScope == types.RecordScopeFlow && r.evidence != nil {
			published := *record
			published.Scope = publishScope
			if err := r.evidence.Publish(ctx, session.ID, published); err != nil {
				return execution, err
			}
		}
		if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventSharedRecordPublished,
				FlowSessionID: session.ID,
				FlowTurnID:    flowTurn.ID,
				TeamSessionID: teamSession.ID,
				TeamTurnID:    teamTurn.ID,
			},
			Payload: map[string]any{"record": *record},
		}); err != nil {
			return execution, err
		}
	}

	// Same reason as finishTurn: a cancelled execution still has to record that
	// the TeamTurn ended. The recovery check pairs started/completed events, so a
	// TeamTurn with only a start makes the session "have unfinished execution",
	// and a session in that state refuses new input until it is recovered.
	ctx = writeEvenIfCancelled(ctx)

	eventType := types.EventTeamTurnEnded
	turnCost := teamTurnCost(teamResult.Turn, teamSession.TaskKey, teamResult)
	recordTeamTurnCost(turnCost)
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: session.ID,
			FlowTurnID:    flowTurn.ID,
			TeamSessionID: teamSession.ID,
			TeamTurnID:    teamTurn.ID,
			TeamID:        teamTurn.TeamID,
			Attempt:       teamTurn.Attempt,
			RecoveryOf:    teamTurn.RecoveryOf,
		},
		Payload: map[string]any{
			"team_result": trimTeamResultBodies(teamResult),
			// Same two fields as the flow-level event: a consumer should never
			// have to dig into the nested turn to learn how it ended.
			"stop_reason": string(teamResult.Turn.StopReason),
			"awaiting":    string(teamResult.Turn.Awaiting),
			// Cost attribution for this TeamTurn: task_key, duration_ms,
			// model_rounds, tool_calls and tokens, so a reader can aggregate
			// by task_key without re-deriving from team_result.
			"cost": teamTurnCostPayload(turnCost),
		},
	}); err != nil {
		return execution, err
	}
	teamSession.Status = sessionStatusForTurn(teamResult.Turn.StopReason, teamResult.Turn.Awaiting)
	if teamSession.IsIsolated() && teamSession.DispatchedBy != nil &&
		teamSession.DispatchedBy.TeamSessionID == session.ID && terminalSessionStatus(teamSession.Status) {
		// A person's instance is not closed by a Team tool call: nobody can call
		// TeamSession(action=close) for it, and an open instance counts toward
		// the session ceiling forever. Finishing the round is what closes it;
		// dispatching the same task_key again reopens the same instance.
		closedAt := now
		teamSession.Status = types.SessionClosed
		teamSession.ClosedAt = &closedAt
	}
	teamSession.UpdatedAt = now
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionUpdated,
			FlowSessionID: session.ID,
			FlowTurnID:    flowTurn.ID,
			TeamSessionID: teamSession.ID,
			TeamTurnID:    teamTurn.ID,
			Attempt:       teamTurn.Attempt,
			RecoveryOf:    teamTurn.RecoveryOf,
		},
		Payload: map[string]any{"team_session": teamSession},
	}); err != nil {
		return execution, err
	}

	execution.result = teamResult
	execution.next = next
	// A Team-level execution error is represented in TeamTurnResult so the
	// Flow can report it to the Team that activated it. It is not an automatic
	// replay request; only an explicit activate route may run work again.
	return execution, nil
}

// failureReply is what a failed turn says when the model narrated success
// instead. It names the failure so a client that only relays replies still
// tells the user something actionable.
func failureReply(err error) string {
	if err == nil {
		return ""
	}
	return "The request could not be completed: " + err.Error()
}

// failedTeamCalls reports why each Team call in this turn failed, and whether
// none of them succeeded. It returns noneSucceeded=false as soon as one call
// produced a result, so a turn that recovered from a refusal is not marked
// failed for the attempt that did not land.
func failedTeamCalls(results []types.TeamTurnResult) (reasons []string, noneSucceeded bool) {
	noneSucceeded = true
	for _, result := range results {
		failed := result.Turn.StopReason == types.StopFailed || strings.TrimSpace(result.Error) != ""
		if !failed {
			noneSucceeded = false
			continue
		}
		reason := strings.TrimSpace(result.Error)
		if reason == "" && result.Next != nil {
			reason = strings.TrimSpace(result.Next.Reason)
		}
		if reason == "" {
			reason = "team execution failed"
		}
		if result.Turn.TeamID != "" {
			reason = result.Turn.TeamID + ": " + reason
		}
		reasons = append(reasons, reason)
	}
	if len(results) == 0 {
		noneSucceeded = false
	}
	return reasons, noneSucceeded
}

// turnDispatchedWork reports whether this turn has a successful dispatch of
// its own: a routed Team other than the starting one that did not fail, or a
// Team tool task created by the starting Team after the turn began.
func (r *Runtime) turnDispatchedWork(ctx context.Context, sessionID, starter string, results []types.TeamTurnResult, turnStartedAt time.Time) bool {
	for _, result := range results {
		if result.Turn.TeamID == starter {
			continue
		}
		if result.Turn.StopReason != types.StopFailed && strings.TrimSpace(result.Error) == "" {
			return true
		}
	}
	if r.tasks == nil || turnStartedAt.IsZero() {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun || task.TeamID != starter {
			continue
		}
		if !task.CreatedAt.Before(turnStartedAt) {
			return true
		}
	}
	return false
}

// markRecordDelivered records that a route wake handed the callee's conclusion
// records to target. Metadata records (TaskBrief/TaskSummary) are bookkeeping,
// not conclusions, and are left out.
func (r *Runtime) markRecordDelivered(ctx context.Context, session types.FlowSession, turn types.FlowTurn, execution teamExecution, target string) error {
	target = strings.TrimSpace(target)
	if target == "" || target == execution.activation.teamID {
		return nil
	}
	ids := make([]string, 0, len(execution.result.Records))
	seen := make(map[string]struct{}, len(execution.result.Records))
	for _, record := range execution.result.Records {
		if record.Scope != types.RecordScopeFlow || strings.TrimSpace(record.RecordID) == "" {
			continue
		}
		if record.Kind == "task_summary" || record.Kind == "task_brief" {
			continue
		}
		if _, dup := seen[record.RecordID]; dup {
			continue
		}
		seen[record.RecordID] = struct{}{}
		ids = append(ids, record.RecordID)
	}
	if len(ids) == 0 {
		return nil
	}
	return r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventSharedRecordDelivered,
			FlowSessionID: session.ID,
			FlowTurnID:    turn.ID,
			TeamID:        target,
			TeamTurnID:    execution.result.Turn.ID,
		},
		Payload: map[string]any{
			"team":       target,
			"from_team":  execution.activation.teamID,
			"record_ids": ids,
		},
	})
}

func (r *Runtime) publishFlowRecord(
	ctx context.Context,
	session types.FlowSession,
	flowTurn types.FlowTurn,
	record types.SharedRecord,
) error {
	if r.evidence != nil {
		if err := r.evidence.Publish(ctx, session.ID, record); err != nil {
			return err
		}
	}
	return r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventSharedRecordPublished,
			FlowSessionID: session.ID,
			FlowTurnID:    flowTurn.ID,
			TeamID:        record.Producer.TeamID,
			TeamTurnID:    record.Producer.TeamTurnID,
			CallID:        record.Producer.CallID,
			CallTurnID:    record.Producer.CallTurnID,
		},
		Payload: map[string]any{"record": record},
	})
}

func teamFailureRecord(flowTurn types.FlowTurn, execution teamExecution) *types.SharedRecord {
	teamResult := execution.result
	if teamResult.Error == "" && teamResult.Turn.StopReason != types.StopFailed {
		return nil
	}
	// A Team nobody activated (the entry) has nobody to report to. Its
	// failure is terminal for this FlowTurn and is returned to the caller
	// directly rather than wrapped as another coordination record.
	if execution.activation.activator == "" {
		return nil
	}

	failedCalls := make([]string, 0)
	callErrors := make(map[string]string)
	for callID, callResult := range teamResult.CallResults {
		if callResult.Status != types.TurnFailed && callResult.Error == "" {
			continue
		}
		failedCalls = append(failedCalls, callID)
		if callResult.Error != "" {
			callErrors[callID] = callResult.Error
		}
	}
	sort.Strings(failedCalls)

	reason := strings.TrimSpace(teamResult.Error)
	if reason == "" && teamResult.Next != nil {
		reason = strings.TrimSpace(teamResult.Next.Reason)
	}
	if reason == "" {
		reason = "team execution failed"
	}

	data := map[string]any{
		"team_id":         execution.activation.teamID,
		"team_turn_id":    teamResult.Turn.ID,
		"status":          string(types.TurnFailed),
		"reason":          reason,
		"failed_calls":    failedCalls,
		"call_errors":     callErrors,
		"automatic_retry": false,
	}
	recordID := fmt.Sprintf(
		"team-failure-%s-%s",
		flowTurn.ID,
		execution.activation.teamID,
	)
	return &types.SharedRecord{
		RecordID: recordID,
		Kind:     "team_failure",
		Name:     "TeamFailureReport",
		Scope:    types.RecordScopeFlow,
		Producer: types.ProducerRef{
			FlowSessionID: flowTurn.FlowSessionID,
			FlowTurnID:    flowTurn.ID,
			TeamID:        execution.activation.teamID,
			TeamTurnID:    teamResult.Turn.ID,
			TeamSessionID: execution.session.ID,
			TaskContextID: recordTaskContextOf(execution.session),
		},
		Summary:   fmt.Sprintf("Team %q failed: %s", execution.activation.teamID, reason),
		Data:      data,
		Status:    types.RecordActive,
		Revision:  1,
		CreatedAt: time.Now().UTC(),
	}
}

// withDeliveries attaches the user-facing mailbox results to the turn result
// before the turn event is written, so callers relaying the event see them.
