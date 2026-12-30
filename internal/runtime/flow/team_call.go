package flow

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/heron-ai/heron-engine/internal/logging"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// turnOriginTool marks a turn started by an Agent's tool call rather than by a
// user message or a mailbox wake-up.
const turnOriginTool = "tool"

// RunTeam executes one Team on behalf of an Agent's Team tool call.
//
// It is the tool-shaped entry point for collaboration: the caller has already
// handed a task handle back to the model, and this runs the callee. The outcome
// becomes the tool result, so no mailbox round trip is involved and the caller's
// conversation keeps its own message list.
//
// Two calls for the same Team in one session cannot run at once: a Team is a
// single execution unit, so the second call is refused rather than interleaved.
func (r *Runtime) RunTeam(ctx context.Context, spec types.TeamCallSpec) (types.TeamCallOutcome, error) {
	if spec.FlowSessionID == "" {
		return types.TeamCallOutcome{}, fmt.Errorf("team call requires a flow session")
	}
	if spec.TeamID == "" {
		return types.TeamCallOutcome{}, fmt.Errorf("team call requires a team id")
	}
	session, err := r.loadSession(ctx, spec.FlowSessionID)
	if err != nil {
		return types.TeamCallOutcome{}, err
	}
	defs := r.definitions.Snapshot()
	binding, ok := defs.Flow.Teams[spec.TeamID]
	if !ok {
		return types.TeamCallOutcome{
			Status: "failed",
			Error:  fmt.Sprintf("team %q is not configured in flow", spec.TeamID),
		}, nil
	}
	// A user_only binding is an entrance, not a collaborator: the Team tool is
	// how one Team hands work to another, and an entrance that answers questions
	// about the Flow itself must not be reachable that way. The check lives here
	// rather than in the tool schema because a model can still write a name the
	// schema never offered.
	if binding.UserOnly {
		return types.TeamCallOutcome{
			Status: "failed",
			Error:  fmt.Sprintf("team %q only accepts a turn started by a person; the Team tool cannot reach it", spec.TeamID),
		}, nil
	}
	lifecycle := binding.EffectiveLifecycle()
	seq := 0
	plan := taskDispatch{}
	var taskSlot *taskSlotReservation
	if lifecycle.IsIsolated() {
		if strings.TrimSpace(spec.TaskKey) == "" {
			return types.TeamCallOutcome{
				Status: "failed",
				Error:  fmt.Sprintf("team %q uses lifecycle isolated; task_key is required so the task can be found again", spec.TeamID),
			}, nil
		}
		resolved, resolveErr := r.resolveTaskDispatch(ctx, session.ID, spec.TeamID, strings.TrimSpace(spec.TaskKey), spec.DispatchedBy)
		if resolveErr != nil {
			return types.TeamCallOutcome{
				Status:  "failed",
				Error:   resolveErr.Error(),
				TaskKey: spec.TaskKey,
			}, nil
		}
		if resolved.created && spec.Authorization != nil {
			// Freeze the grant with the task: from here on it is the task's
			// permission, not the caller's latest opinion.
			frozen := *spec.Authorization
			if frozen.GrantedAt.IsZero() {
				frozen.GrantedAt = time.Now().UTC()
			}
			resolved.authorization = &frozen
		}
		if !resolved.created && !resolved.authorization.ScopesEqual(spec.Authorization) {
			return types.TeamCallOutcome{
				Status:  "failed",
				TaskKey: spec.TaskKey,
				Error: fmt.Sprintf(
					"task %q is frozen with a different authorization; continuing it may not change the granted scope",
					spec.TaskKey),
			}, nil
		}
		plan = resolved
		seq = plan.sessionSeq
		if plan.created {
			slot, limitErr := r.checkTaskLimits(ctx, session.ID, plan, defs.Limits.WithDefaults(),
				"close finished tasks with TeamSession(action=close) before dispatching more", spec.DurableTask)
			if limitErr != nil {
				return types.TeamCallOutcome{
					Status:  "failed",
					Error:   limitErr.Error(),
					TaskKey: spec.TaskKey,
				}, nil
			}
			// Held until executeTeamTurn writes the instance's created event;
			// released on every early return as well.
			taskSlot = slot
			defer taskSlot.Release()
		}
	}
	// A dispatched Team reads the records its binding declares, selected from
	// the session history. Passing none made `inputs.flow_records` a promise the
	// dispatch path never kept: every command call that templated a record
	// failed before any agent ran.
	r.waitForCallerTurn(ctx, session.ID, defs, spec, binding)
	records, loadErr := r.loadHistoricalFlowRecords(ctx, session.ID)
	if loadErr != nil {
		return types.TeamCallOutcome{
			Status:  "failed",
			Error:   fmt.Sprintf("load flow records for dispatch: %v", loadErr),
			TaskKey: spec.TaskKey,
		}, nil
	}

	now := time.Now().UTC()
	// The window opens when the caller handed the task over, so a record
	// published after that instant — including the caller's own output — is
	// readable while an older turn's verdict is not mistaken for this task's.
	dispatchSince := spec.DispatchedAt
	if dispatchSince.IsZero() {
		dispatchSince = now
	}
	// The record window is inherited from the caller turn when the dispatch
	// carries one: an upstream record of this task (a Team's result handed to
	// the next Team) predates this dispatch and still belongs to the task.
	// Without an inherited window the dispatch instant stays the start.
	recordSince := spec.RecordSince
	if recordSince.IsZero() {
		recordSince = dispatchSince
	}
	// The parameters a dispatch needs ride on the caller's output record, which
	// is still pending while this task is in flight. Read it as active for this
	// dispatch; the store keeps saying "work in flight" for everyone else.
	records = promoteDispatchRecords(records, callerOutputRecord(defs, spec.CallerTeam), dispatchSince)
	var carriedRecords []types.SharedRecord
	if len(spec.Records) > 0 {
		visible := callerVisibleRecordNames(defs, spec.CallerTeam)
		var unknown []string
		carriedRecords, unknown = resolveCarriedRecords(records, spec.Records, visible)
		if len(unknown) > 0 {
			available := sortedStringSet(visible)
			if len(available) == 0 {
				available = []string{"none"}
			}
			return types.TeamCallOutcome{
				Status: "failed",
				Error: fmt.Sprintf(
					"records %s cannot be carried from team %q: the caller may pass only active Flow records it reads or produces; available: %s",
					strings.Join(unknown, ", "), spec.CallerTeam, strings.Join(available, ", ")),
				TaskKey: spec.TaskKey,
			}, nil
		}
	}
	input := teamCallInputText(spec.Item)
	// The slot covers the callee's round only. It is taken right before the
	// round and released right after: the settle wait below waits for the
	// callee to conclude with another round, and that round needs this same
	// slot — holding it while waiting deadlocks the call against itself.
	// Waiting for the caller's record happens before the slot is taken so a
	// dispatch that is only waiting does not block the Team either.
	if err := r.acquireTeamSlot(ctx, session.ID, spec.TeamID, seq); err != nil {
		return types.TeamCallOutcome{
			Status:  "failed",
			Error:   err.Error(),
			TaskKey: spec.TaskKey,
		}, nil
	}
	slotHeld := true
	releaseSlot := func() {
		if !slotHeld {
			return
		}
		slotHeld = false
		r.clearTeamBusySeq(session.ID, spec.TeamID, seq)
	}
	defer releaseSlot()

	// The call runs as its own Flow turn: the Team's events, budget and
	// recovery stay attributable, and the caller's turn is not extended by the
	// callee's duration.
	flowTurn := types.FlowTurn{
		ID:            newID("ft"),
		FlowSessionID: session.ID,
		Input:         input,
		Origin:        turnOriginTool,
		StartedAt:     now,
	}
	execution, runErr := r.executeTeamTurn(withSameTaskSessions(ctx, plan.taskSessions), defs, session, flowTurn,
		activation{
			teamID:             spec.TeamID,
			callerTeam:         spec.CallerTeam,
			sessionSeq:         seq,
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
			dispatchParams:     spec.DispatchParams,
			carriedRecords:     carriedRecords,
			taskSlot:           taskSlot,
		},
		teamCallInput(input, spec.DispatchParams), records, recordSince, nil)
	releaseSlot()
	failedOutcome := func(message string, withHandle bool) types.TeamCallOutcome {
		outcome := types.TeamCallOutcome{Status: "failed", Error: message, TaskKey: spec.TaskKey}
		if withHandle {
			outcome.TeamSessionID = execution.session.ID
			outcome.Reopened = plan.reopened
		}
		return outcome
	}
	if runErr != nil {
		execution.result.Error = runErr.Error()
		r.publishDispatchedTaskSummary(ctx, session, flowTurn, execution)
		return failedOutcome(runErr.Error(), true), nil
	}
	// A Team that called no tool did nothing: it did not look anything up, did
	// not hand work on, did not write. Its reply is a sentence about work it is
	// not doing — s19's "已转给执行侧核实…" arrived this way, in eight seconds,
	// with the task never leaving the caller.
	//
	// The rule only applies to a Team that HAS tools. An agent whose whole job
	// is to answer a question (no Read, no Bash, no Team) is finished when it
	// replies; requiring a tool call there fails every such call and the caller
	// is told the callee "did not do the work" after it already did
	// (minimal A→B fixture, 2026-10-27: worker answered the version, was marked
	// failed, and the entry agent retried twice before giving up).
	if spec.CallerTeam != "" && totalToolCalls(execution.result) == 0 && teamDeclaresTools(defs, spec.TeamID) {
		// A call that failed before any agent ran is the reason there was no
		// work, and it names something the caller can act on. Reporting only
		// "no tool was called" sends the caller looking for an agent that never
		// started.
		if detail := firstCallFailure(execution.result.CallResults); detail != "" {
			message := fmt.Sprintf("team %q could not start its calls: %s", spec.TeamID, detail)
			execution.result.Error = message
			r.publishDispatchedTaskSummary(ctx, session, flowTurn, execution)
			return failedOutcome(message, true), nil
		}
		// A continued task already did its work in an earlier round: a follow-up
		// that only asks about what was found reads the answer from that context
		// and needs no new tool call. The guard stays for a fresh dispatch and
		// for a continuation that produced no reply at all.
		continued := plan.dispatchCount > 1 || plan.reopened
		if !continued || strings.TrimSpace(execution.result.Reply) == "" {
			message := fmt.Sprintf("team %q finished without calling any tool, so it did not do the work", spec.TeamID)
			execution.result.Error = message
			r.publishDispatchedTaskSummary(ctx, session, flowTurn, execution)
			return failedOutcome(message, true), nil
		}
	}

	// A caller wants the callee's answer, not its process. When the callee hands
	// work further down, its first turn ends with "I dispatched it" — returning
	// that reads as a result and invites the caller to dispatch again. Wait for
	// the callee to settle, then report what it actually concluded.
	// Dispatching is a tool call now, so the callee's route stays "proceed" even
	// when it handed work further down. What proves it has not finished is its
	// own pending call, not the route: the route-based test never fired and the
	// callee's "I dispatched it" was handed back as the answer.
	// Only calls this dispatch itself launched should hold its conclusion back.
	// A call from an earlier dispatch (still pending) is that dispatch's
	// business: waiting on it made a fresh message's reply wait for the whole
	// earlier chain, even after the callee already answered it.
	logTeamCallFrame("team call entered", spec.CallerTeam, spec.TeamID, map[string]any{
		"pending_downstream": r.hasPendingTeamCallSince(ctx, session.ID, spec.TeamID, spec.DispatchedAt),
	})
	settledDispatched := false
	if r.hasPendingTeamCallSince(ctx, session.ID, spec.TeamID, spec.DispatchedAt) {
		if settled := r.awaitTeamSettlement(ctx, session.ID, spec.TeamID); settled != nil {
			settledState := "settled"
			switch settled.Status {
			case "dispatched":
				// The slot was handed to a task queued behind this dispatch: the
				// callee's own round answered, but downstream work is still in
				// flight, so this is a receipt, not the final conclusion.
				settledState = "yielded"
				settledDispatched = true
			default:
				execution.result.Reply = settled.Reply
				execution.result.Error = settled.Error
				execution.next = nil
			}
			logTeamCallFrame("team call waited", spec.CallerTeam, spec.TeamID,
				map[string]any{"outcome": settledState})
		}
	}
	status := teamCallStatus(execution)
	if settledDispatched && execution.result.Error == "" {
		status = "dispatched"
	}
	outcome := types.TeamCallOutcome{
		Status:        status,
		Reply:         execution.result.Reply,
		Error:         execution.result.Error,
		Quiet:         quietOutcome(execution),
		TeamSessionID: execution.session.ID,
		TaskKey:       spec.TaskKey,
		Reopened:      plan.reopened,
	}
	for _, record := range execution.result.Records {
		if record.Name != "" {
			outcome.Records = append(outcome.Records, record.Name)
		}
	}
	// Publish the milestone summary after every outcome decision: a failed
	// call must not report done and a successful one must not be skipped.
	r.publishDispatchedTaskSummary(ctx, session, flowTurn, execution)
	return outcome, nil
}

// quietOutcome reports whether the callee's route named nobody to wake: its
// on_proceed table matched the recorded value with an empty target list. The
// result still belongs to the caller's conversation, but it is an intermediate
// round rather than a conclusion the caller has to relay.
func quietOutcome(execution teamExecution) bool {
	if execution.result.Error != "" {
		return false
	}
	targets, explicit := fixedTargets(execution.binding, execution.result.Records)
	return explicit && len(targets) == 0
}

// publishDispatchedTaskSummary publishes the bounded TaskSummary of a
// dispatched isolated task and notifies subscribed observers. It is called at
// each terminal decision of RunTeam with the final execution result so the
// summary status cannot disagree with the outcome the caller receives.
func (r *Runtime) publishDispatchedTaskSummary(ctx context.Context, session types.FlowSession, flowTurn types.FlowTurn, execution teamExecution) {
	if r == nil {
		return
	}
	summary := r.taskSummaryRecord(flowTurn, execution)
	if summary == nil {
		return
	}
	if err := r.publishFlowRecord(ctx, session, flowTurn, *summary); err != nil {
		logging.Warn("publish task summary for dispatched task", map[string]any{
			"flow_session_id": session.ID,
			"team_id":         execution.activation.teamID,
			"error":           err.Error(),
		})
		return
	}
	r.notifyTaskSubscribers(ctx, session, flowTurn, execution, *summary)
}

// teamCallStatus maps the callee's route to the status the caller sees.
func teamCallStatus(execution teamExecution) string {
	if execution.result.Error != "" {
		return "failed"
	}
	if execution.next == nil {
		return "done"
	}
	switch execution.next.Action {
	case types.NextFail:
		return "failed"
	case types.NextActivate, types.NextCoordinate:
		// The callee handed work further down. This is an answer from the
		// caller's point of view only when it comes back; report the fact so
		// the caller does not read it as a conclusion.
		return "dispatched"
	}
	return "done"
}

// teamCallInputText renders the tool call's item as the Team's task text.
// teamCallInput puts the dispatch parameters into the callee's input so the
// agent prompt carries them without a record: a parameter exists before any
// turn ends, which is the point of handing it over at dispatch time.
func teamCallInput(base string, params map[string]string) string {
	if len(params) == 0 {
		return base
	}
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	var bob strings.Builder
	if strings.TrimSpace(base) != "" {
		bob.WriteString(base)
		bob.WriteString("\n\n")
	}
	bob.WriteString("## Dispatch parameters\n")
	for _, name := range names {
		bob.WriteString("- " + name + ": " + params[name] + "\n")
	}
	return bob.String()
}

func teamCallInputText(item any) string {
	switch value := item.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(value)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return fmt.Sprint(value)
		}
		return string(data)
	}
}

// ListTeams projects the caller's edges into a catalog the model can read.
//
// Configuration stays the source of truth: the entries are derived from the
// Flow definition on every call, so editing flows/default.yml changes what a
// model sees without touching a prompt.
