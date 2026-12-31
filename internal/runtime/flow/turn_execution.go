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

func (r *Runtime) runTurnWithContext(ctx context.Context, session types.FlowSession, input string, blocks []types.ContextBlock, target, taskKey string) (types.FlowTurnResult, error) {
	return r.runTurnWithContextOrigin(ctx, session, input, blocks, target, taskKey, "", nil, nil)
}

// runTurnWithContextOrigin is runTurnWithContext for a turn that carries an
// explicit origin (event / schedule) and the dispatch values its event's
// mapping produced. The origin is "" for an ordinary user turn.
func (r *Runtime) runTurnWithContextOrigin(
	ctx context.Context,
	session types.FlowSession,
	input string,
	blocks []types.ContextBlock,
	target, taskKey, origin string,
	dispatchParams map[string]string,
	trigger *types.TriggerInfo,
) (types.FlowTurnResult, error) {
	if origin == "" {
		origin = turnOriginUser
	}
	defs := r.definitions.Snapshot()
	if strings.TrimSpace(target) == "" {
		return r.runTurnWithOrigin(ctx, defs, session, input, blocks, []activation{
			{teamID: defs.Flow.EntryTeamID, trigger: trigger},
		}, origin, time.Time{}, nil, nil)
	}
	// An explicitly named Team carries force. The in-turn gate judges depends_on
	// by what finished inside *this* turn, which cannot see a dependency that ran
	// in an earlier one; the caller already answered that question against the
	// session's records before the turn started, so re-asking it here would refuse
	// exactly the case "@name" exists for: continue from this step.
	work, err := r.userActivation(ctx, session.ID, target, taskKey, true)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	work.dispatchParams = dispatchParams
	work.trigger = trigger
	return r.runTurnWithOrigin(ctx, defs, session, input, blocks, []activation{work}, origin, time.Time{}, nil, nil)
}

func (r *Runtime) runTurnWithActivations(
	ctx context.Context,
	session types.FlowSession,
	input string,
	initial []activation,
) (types.FlowTurnResult, error) {
	return r.runTurnWithActivationsAndContext(ctx, r.definitions.Snapshot(), session, input, nil, initial)
}

// runTurnWithActivationsAndContext executes one FlowTurn against defs. defs is
// the single snapshot for the whole turn: the activation queue, the routing
// decisions and the team/agent resolution all read it, and nothing in the turn
// re-reads the store. A Swap that lands mid-turn therefore takes effect on the
// next turn, not on this one.
func (r *Runtime) runTurnWithActivationsAndContext(
	ctx context.Context,
	defs *types.Definitions,
	session types.FlowSession,
	input string,
	blocks []types.ContextBlock,
	initial []activation,
) (types.FlowTurnResult, error) {
	return r.runTurnWithOrigin(ctx, defs, session, input, blocks, initial, turnOriginUser, time.Time{}, nil, nil)
}

// Turn origin values recorded on FlowTurn.Origin.
const (
	// turnOriginUser is a turn started from the caller's input, the only turn
	// whose reply is an answer to what the user asked.
	turnOriginUser = "user"
	// turnOriginMailbox is a turn woken by async dispatch mail: a Team reports
	// back, or the entry Team summarises what came back.
	turnOriginMailbox = "mailbox"
	// turnOriginResume is a turn that continues a paused Tool call or approval.
	turnOriginResume = "resume"
	// turnOriginWakeup is a turn the session started for itself, from a note
	// its own model left earlier. It is not a response to anything the user
	// said, and its input block is placed in the system section for that
	// reason.
	turnOriginWakeup = "wakeup"
	// turnOriginEvent is a turn an external event started. Nothing in the
	// session asked for it, so its reply answers an event and not a person.
	turnOriginEvent = "event"
	// turnOriginSchedule is a turn a schedule started, on the same footing as
	// an external event.
	turnOriginSchedule = "schedule"
)

// turnOriginText phrases one turn's origin for the model. The input text alone
// cannot carry this: every wake-up replays the sentence the user originally
// typed, so a turn that exists because a dispatched Team reported back reads
// exactly like a fresh request. Answering it as a fresh request dispatches the
// same work a second time.
func turnOriginText(origin string) string {
	switch origin {
	case turnOriginUser:
		return "user — the message below is the user's own request."
	case turnOriginMailbox:
		return "mailbox — a dispatched team reported back; the user did not send a new message."
	case turnOriginResume:
		return "resume — this turn continues a paused tool call or approval."
	case turnOriginWakeup:
		return "wakeup — the session scheduled this turn for itself; there is no new user message."
	case turnOriginEvent:
		return "event — an external event triggered this turn, not the user; no one is waiting on a reply, so reply silent when there is nothing new to say."
	case turnOriginSchedule:
		return "schedule — the scheduler triggered this turn, not the user; no one is waiting on a reply, so reply silent when there is nothing new to say."
	default:
		return ""
	}
}

// turnOriginWithTrigger names the event behind an event turn: the origin text
// alone says "an event", not which source or type, and the model needs both to
// tell one event from another.
func turnOriginWithTrigger(text string, trigger *types.TriggerInfo) string {
	if trigger == nil {
		return text
	}
	return fmt.Sprintf("%s (source=%s, type=%s, event_id=%s)", text, trigger.Source, trigger.Type, trigger.EventID)
}

// sessionEnvironmentText names the session a turn belongs to and its temporary
// directory. The same values reach a Bash process as HERON_* environment
// variables, and the file tools take the workspace-relative path.
func sessionEnvironmentText(flowSessionID, teamSessionID, taskKey string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- flow_session_id: %s (Bash: $HERON_FLOW_SESSION_ID)\n", flowSessionID)
	if strings.TrimSpace(teamSessionID) != "" {
		fmt.Fprintf(&b, "- team_session_id: %s (Bash: $HERON_TEAM_SESSION_ID)\n", teamSessionID)
	}
	if key := strings.TrimSpace(taskKey); key != "" {
		fmt.Fprintf(&b, "- task_key: %s (isolated task identity: reuse it for every child Team dispatch, TeamSession call and task reply; do not invent a new key)\n", key)
	}
	if tmp := storage.SessionTmpDir(flowSessionID); tmp != "" {
		fmt.Fprintf(&b, "- session temp dir, workspace-relative: %s/ (Bash: $HERON_TMP_DIR is its absolute path)\n", tmp)
	}
	return strings.TrimRight(b.String(), "\n")
}

// resultRelayBlocks is the origin block a result-relay turn carries. It cannot
// live in turnOriginText: the "tool" origin also marks the callee's own flow
// turn, which is doing the dispatched work rather than relaying its result.
func resultRelayBlocks() []types.ContextBlock {
	return []types.ContextBlock{{
		Kind:         types.ContextBlockTurnOrigin,
		Text:         "tool — a dispatched team returned its result; relay that conclusion to the user; the user did not send a new message.",
		Source:       "harness",
		Stability:    "dynamic",
		Priority:     60,
		Compressible: false,
	}}
}

// runTurnWithOrigin is runTurnWithActivationsAndContext with an explicit
// origin: caller input, a mailbox wake-up, or a resumed Tool call/approval.
// Only a mailbox wake-up can be an intermediate turn; a resume is the caller
// finishing what it started, so its reply answers them.
func (r *Runtime) runTurnWithOrigin(
	ctx context.Context,
	defs *types.Definitions,
	session types.FlowSession,
	input string,
	blocks []types.ContextBlock,
	initial []activation,
	origin string,
	scopeSince time.Time,
	deliveries []types.UserDelivery,
	// pendingFailure is a condition the caller already knows is fatal for this
	// turn — a dispatched Team that came back failed, for instance. The turn
	// still runs (the model may say something useful about it), but it ends
	// failed and its text is not published as a conclusion: a turn whose work
	// did not happen must not read as an answer.
	pendingFailure error,
) (types.FlowTurnResult, error) {
	// One snapshot for the whole turn: the limits are resolved once here, so a
	// reload mid-turn changes the next turn, not this one.
	limits := r.effectiveLimits(defs)
	// Publish that this process owns a live turn for the session, so a message
	// arriving mid-turn is queued rather than mistaken for a crash leftover.
	startingTeam := ""
	if len(initial) > 0 {
		startingTeam = initial[0].teamID
	}
	ctx, clearRunning := r.markTurnRunningFor(ctx, session.ID, startingTeam, origin)
	// Clear the running mark before draining: a drain that starts while this
	// turn is still registered sees its own Team as busy, skips the queued
	// message and assumes this turn will drain again when it ends. Nothing does
	// after the mark is gone, so the queued message would never start.
	defer func() {
		clearRunning()
		go r.drainQueuedInput(context.Background(), session.ID)
	}()
	// A turn that returns before its initial activation ever runs (a refused
	// dependency, a nil team runtime) must give its reserved active-instance
	// slot back; Release is idempotent, so the normal path is unaffected.
	for _, initialActivation := range initial {
		slot := initialActivation.taskSlot
		defer slot.Release()
	}
	r.closeInterruptedTurns(ctx, session.ID)
	if err := r.validateDependencies(session.FlowID); err != nil {
		return types.FlowTurnResult{}, err
	}
	if r.teams == nil {
		return types.FlowTurnResult{}, errors.New("team runtime is nil")
	}

	session.Status = types.SessionRunning
	session.UpdatedAt = time.Now().UTC()
	flowAttempt := 1
	recoveryOf := ""
	for _, initialActivation := range initial {
		if initialActivation.attempt > flowAttempt {
			flowAttempt = initialActivation.attempt
		}
		if recoveryOf == "" {
			recoveryOf = initialActivation.recoveryOf
		}
	}
	turn := types.FlowTurn{
		ID:            newID("ft"),
		FlowSessionID: session.ID,
		// Origin of this turn, and whether its reply answers the user. A
		// wake-up that activates a Team without a caller (the entry Team
		// summarising its inbox) is the last hop of a chained return and is
		// the only mailbox turn worth relaying; a wake-up with an activator
		// just hands work or a result upstream.
		Origin:        origin,
		Intermediate:  origin == turnOriginMailbox && callerTeamOf(initial) != "",
		Attempt:       flowAttempt,
		RecoveryOf:    recoveryOf,
		Input:         input,
		ContextBlocks: blocks,
		StartedAt:     time.Now().UTC(),
	}
	// 用户回合以本轮开始时间为界；被唤起的回合由调用方给出邮箱到达时间。
	// 早于该时间的记录回答的是上一个问题，不能当作本轮已确认的事实。
	if scopeSince.IsZero() {
		scopeSince = turn.StartedAt
	}
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionUpdated,
			FlowSessionID: session.ID,
			FlowTurnID:    turn.ID,
		},
		Payload: map[string]any{"session": session},
	}); err != nil {
		return types.FlowTurnResult{}, err
	}
	if err := r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnStarted,
			FlowSessionID: session.ID,
			FlowTurnID:    turn.ID,
			Attempt:       turn.Attempt,
			RecoveryOf:    turn.RecoveryOf,
		},
		Payload: map[string]any{
			"turn":  turn,
			"input": input,
		},
	}); err != nil {
		return types.FlowTurnResult{}, err
	}
	// Info, not debug: these two lines are the join key between the process log
	// and the session's event log. Without them a deployment running at the
	// default level writes nothing that names the session, so "why did this turn
	// hang" can only be answered by reading jsonl and matching timestamps by eye.
	// No input text is logged — the id plus the outcome is what a reader needs.
	logging.Info("flow turn started", map[string]any{
		"flow_session_id": session.ID,
		"flow_turn_id":    turn.ID,
		"origin":          turn.Origin,
		"attempt":         turn.Attempt,
	})

	result := types.FlowTurnResult{
		Session: session,
		Turn:    turn,
	}
	attempts := make(map[string]int)
	queue := make([]activation, 0, len(initial))
	enqueue := func(next activation) {
		if next.attempt <= 0 {
			attempts[next.teamID]++
			next.attempt = attempts[next.teamID]
		} else if next.attempt > attempts[next.teamID] {
			attempts[next.teamID] = next.attempt
		}
		queue = append(queue, next)
	}
	// activators remembers, per Team, who activated it. Only an activate route
	// (or the turn's initial activation) sets it; a return or an on_proceed
	// route does not, so a Team keeps the same activator however often it is
	// reached again.
	activators := make(map[string]string)
	for _, initialActivation := range initial {
		initialActivation.activator = initialActivation.callerTeam
		activators[initialActivation.teamID] = initialActivation.activator
		enqueue(initialActivation)
	}
	routeTo := func(target, from string) activation {
		return activation{teamID: target, callerTeam: from, activator: activators[target]}
	}
	completedTeams := make(map[string]bool)
	failedTeams := make(map[string]bool)
	coordinateRetries := make(map[string]int)
	// asyncDispatched records whether this turn handed work to the background
	// mailbox dispatcher, and the IDs of the work messages it posted. It only
	// changes the end-of-turn bookkeeping (an extra batch-dispatched event);
	// the terminal status stays waiting_input, because a dispatch turn is
	// meant to end and accept further input.
	asyncDispatched := false
	asyncMessageIDs := make([]string, 0)
	// recordDispatched emits the batch-dispatched fact at most once per turn.
	// The dispatch itself happened earlier in the turn and is already on
	// record; this event is only its end-of-turn bookkeeping, so it must be
	// written at every normal exit but never twice along the fall-through path
	// (queue-empty → loop exit). Failure exits deliberately skip it along with
	// the rest of the turn bookkeeping: a turn that ends failed does not
	// complete its trailing write-out, matching finishTurn's own discipline.
	dispatchedRecorded := false
	recordDispatched := func() {
		if asyncDispatched && !dispatchedRecorded {
			r.recordBatchDispatched(ctx, session, turn, asyncMessageIDs)
			dispatchedRecorded = true
		}
	}
	allRecords, err := r.loadHistoricalFlowRecords(ctx, session.ID)
	if err != nil {
		logging.Error("load historical flow records", map[string]any{
			"flow_session_id": session.ID,
			"flow_turn_id":    turn.ID,
			"error":           err.Error(),
		})
		return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, err)
	}
	if brief := r.taskBriefRecord(turn, input, initial); brief != nil {
		allRecords = append(allRecords, *brief)
		result.Records = append(result.Records, *brief)
		if err := r.publishFlowRecord(ctx, session, turn, *brief); err != nil {
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, err)
		}
	}
	teamTurns := 0
	// finalReply is the reply of the hop that ends this turn: the Team whose
	// route leaves nobody to hand the result to. result.Reply concatenates
	// every hop (an intermediate Team's raw output included), so a caller
	// that relayed it would show the user a RepoFacts JSON blob instead of
	// the answer the entry Team wrote for them.
	//
	// fromEntry distinguishes "the entry Team answered" from "a dispatched
	// Team ran out of things to hand off": both end the turn, but only the
	// first is an answer. A mailbox turn can start with an activator and
	// still end at the entry Team, which makes it the user-facing hop.
	// Wait decisions accumulate across batches instead of being re-declared per
	// batch. A Team that parks waiting for a Tool task or an approval keeps
	// that state even when a later batch ends waiting for the user: the Tool
	// task is still running, and only waiting_tool makes its completion
	// callback resume the session. Per-batch locals let the last batch's
	// decision overwrite the earlier one, so the session reported
	// waiting_input while a Tool task was still outstanding.
	hasWaitInput := false
	hasWaitTool := false
	hasWaitApproval := false

	// Tracked only so a tripped Team-turn backstop can say who looped. A bare
	// count leaves the reader grepping the event stream for the cycle, and
	// the moment the backstop fires is the moment that is hardest to do.
	activationCounts := make(map[string]int)
	var recentActivations []string

	type executionOutcome struct {
		seq       int
		wave      int
		execution teamExecution
		err       error
	}
	type completedExecution struct {
		seq            int
		execution      teamExecution
		failureRecord  *types.SharedRecord
		summaryRecord  *types.SharedRecord
		finalReply     string
		finalFromEntry bool
		finalTeamID    string
		hasFinalReply  bool
	}
	baseRecords := append([]types.SharedRecord(nil), result.Records...)
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	done := make(chan executionOutcome, limits.MaxParallel)
	inFlight := 0
	nextSeq := 0
	var completed []completedExecution
	var firstErr error
	var routeFailure error
	var limitErr *limitError
	var ctxErr error
	var resolvedRoute *types.Route
	// held carries routes whose target is an aggregation point (a Team with an
	// activator, usually the entry). They are flushed into the queue only once
	// nothing is in flight, so the aggregation point still wakes once per wave
	// and sees every sibling's records.
	var held []activation
	// heldRoutes deduplicates aggregation-point routes across one wave: it is
	// reset when held is flushed into the queue.
	heldRoutes := make(map[string]struct{})
	// Routes dedupe within the wave they were dispatched in: the siblings of
	// one dispatch merged into a single activation, while a later hop down the
	// same edge runs in its own wave and still enqueues.
	nextWave := 0
	waveRoutes := make(map[int]map[string]struct{})
	wavePending := make(map[int]int)
	stopping := func() bool {
		return ctxErr != nil || firstErr != nil || routeFailure != nil || limitErr != nil
	}
	// rebuildResult replays the completed executions in dispatch (seq) order so
	// the final slices and reply do not depend on which sibling finished first.
	rebuildResult := func() {
		sorted := make([]completedExecution, len(completed))
		copy(sorted, completed)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].seq < sorted[j].seq })
		var teamResults []types.TeamTurnResult
		var pendingToolTasks []types.PendingToolTask
		var pendingApprovals []types.AgentPendingApproval
		records := append([]types.SharedRecord(nil), baseRecords...)
		reply := ""
		result.FinalReply = ""
		result.FinalReplyFromEntry = false
		result.FinalReplyTeam = ""
		var route *types.Route
		for _, entry := range sorted {
			teamResult := entry.execution.result
			teamResults = append(teamResults, teamResult)
			pendingToolTasks = append(pendingToolTasks, teamResult.PendingToolTasks...)
			pendingApprovals = append(pendingApprovals, teamResult.PendingApprovals...)
			reply = joinReply(reply, teamResult.Reply)
			records = append(records, teamResult.Records...)
			if entry.failureRecord != nil {
				records = append(records, *entry.failureRecord)
			}
			if entry.summaryRecord != nil {
				records = append(records, *entry.summaryRecord)
			}
			if entry.hasFinalReply && strings.TrimSpace(entry.finalReply) != "" {
				result.FinalReply = entry.finalReply
				result.FinalReplyFromEntry = entry.finalFromEntry
				result.FinalReplyTeam = entry.finalTeamID
			}
			next := entry.execution.next
			if next == nil {
				next = &types.Route{Action: types.NextProceed}
			}
			route = next
		}
		result.TeamResults = teamResults
		result.PendingToolTasks = pendingToolTasks
		result.PendingApprovals = pendingApprovals
		result.Reply = reply
		result.Records = records
		resolvedRoute = route
	}
	flushHeld := func() {
		for _, next := range held {
			enqueue(next)
		}
		held = nil
		heldRoutes = make(map[string]struct{})
	}
	markDelivered := func(execution teamExecution, target string) {
		if err := r.markRecordDelivered(ctx, session, turn, execution, target); err != nil {
			logging.Warn("mark route record delivery failed", map[string]any{
				"flow_session_id": session.ID,
				"flow_turn_id":    turn.ID,
				"target":          target,
				"error":           err.Error(),
			})
		}
	}
	enqueueBatchRoute := func(next activation, wave int) {
		key := next.teamID + "\x00" + next.callerTeam
		_, aggregates := activators[next.teamID]
		if aggregates {
			key = next.teamID
			if _, exists := heldRoutes[key]; exists {
				return
			}
			heldRoutes[key] = struct{}{}
			held = append(held, next)
			return
		}
		routes, ok := waveRoutes[wave]
		if !ok {
			routes = make(map[string]struct{})
			waveRoutes[wave] = routes
		}
		if _, exists := routes[key]; exists {
			return
		}
		routes[key] = struct{}{}
		enqueue(next)
	}
	routeExecution := func(execution teamExecution, index int, wave int) {
		setFinalReply := func() {
			completed[index].hasFinalReply = true
			completed[index].finalReply = execution.result.Reply
			completed[index].finalFromEntry = execution.activation.activator == ""
			completed[index].finalTeamID = execution.activation.teamID
		}
		next := execution.next
		if next == nil {
			next = &types.Route{Action: types.NextProceed}
		}
		if execution.result.Turn.Awaiting == types.AwaitingUser {
			// The Team paused mid-execution for user input. Do not route
			// it onward; the FlowTurn ends resumable instead.
			hasWaitInput = true
			setFinalReply()
			return
		}
		switch kind, known := classifyRoute(next.Action); {
		case !known:
			if routeFailure == nil {
				routeFailure = fmt.Errorf("unsupported next action %q", next.Action)
			}
		case kind == routeForward:
			targets, explicit := fixedTargets(execution.binding, execution.result.Records)
			if explicit && len(targets) == 0 {
				// A routes entry with no teams is a deliberate stop: the
				// round ends and nobody is woken, and the result stays in
				// the record stream for whoever asks later.
				return
			}
			if len(targets) == 0 {
				// With no fixed route the result goes back to whoever activated this Team.
				// The entry has no activator, so the FlowTurn ends and waits for the user.
				if execution.activation.activator == "" {
					hasWaitInput = true
					setFinalReply()
					return
				}
				targets = []string{execution.activation.activator}
			}
			for _, target := range targets {
				markDelivered(execution, target)
				enqueueBatchRoute(routeTo(target, execution.activation.teamID), wave)
			}
		case kind == routeRetiredActivate:
			// Collaboration is an asynchronous tool now: a Team hands work to another
			// Team by calling the Team tool, which returns a task handle and delivers the
			// answer as a tool result.
			routeFailure = fmt.Errorf(
				"team %q asked to activate %v: routing dispatch is retired, call the Team tool instead",
				execution.activation.teamID, next.Teams)
			return
		case kind == routeReturn:
			target := next.CallerTeam
			if target == "" {
				target = execution.activation.activator
			}
			if target == "" {
				hasWaitInput = true
				setFinalReply()
				return
			}
			markDelivered(execution, target)
			enqueueBatchRoute(routeTo(target, execution.activation.teamID), wave)
		case kind == routeCoordinate:
			sourceTeam := execution.activation.teamID
			if coordinateRetries[sourceTeam] >= limits.MaxCoordinateRetries {
				routeFailure = fmt.Errorf(
					"team %q exceeded coordinate retry limit (%d): %s",
					sourceTeam,
					limits.MaxCoordinateRetries,
					next.Reason,
				)
				return
			}
			coordinateRetries[sourceTeam]++
			// Hand the decision back to whoever activated this Team; with no activator
			// the user is the one to decide.
			if execution.activation.activator == "" {
				hasWaitInput = true
				setFinalReply()
				return
			}
			markDelivered(execution, execution.activation.activator)
			enqueueBatchRoute(routeTo(execution.activation.activator, execution.activation.teamID), wave)
		case kind == routeStop:
			switch next.Action {
			case types.NextWaitTool:
				hasWaitTool = true
			case types.NextWaitApproval:
				hasWaitApproval = true
			default:
				// Legacy lifecycle values (complete / wait_input) describe the Agent
				// finishing, not an orchestration step. The turn ends on this hop, so its
				// reply is the answer.
				setFinalReply()
			}
		case kind == routeFail:
			if routeFailure == nil {
				routeFailure = errors.New(next.Reason)
			}
		}
	}
	// absorbExecution merges one finished execution and resolves its route
	// immediately, so a ready successor can be dispatched without waiting for
	// its siblings. Everything it touches is owned by this goroutine; workers
	// only send here.
	absorbExecution := func(outcome executionOutcome) {
		execution := outcome.execution
		completed = append(completed, completedExecution{seq: outcome.seq, execution: execution})
		index := len(completed) - 1
		teamResult := execution.result
		allRecords = append(allRecords, teamResult.Records...)
		if teamResult.Error == "" && teamResult.Turn.StopReason != types.StopFailed {
			completedTeams[execution.activation.teamID] = true
		} else {
			failedTeams[execution.activation.teamID] = true
		}
		if teamFailure := teamFailureRecord(turn, execution); teamFailure != nil {
			// A failed intermediate Team is a collaboration result, not
			// an automatic replay request. Publish the failure as a
			// Flow-scope record so the Team that activated it can read it
			// together with the successful sibling Teams' records.
			allRecords = append(allRecords, *teamFailure)
			completed[index].failureRecord = teamFailure
			if err := r.publishFlowRecord(ctx, session, turn, *teamFailure); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
		}
		if summary := r.taskSummaryRecord(turn, execution); summary != nil {
			allRecords = append(allRecords, *summary)
			completed[index].summaryRecord = summary
			if err := r.publishFlowRecord(ctx, session, turn, *summary); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			r.notifyTaskSubscribers(ctx, session, turn, execution, *summary)
		}
		routeExecution(execution, index, outcome.wave)
	}
	absorb := func(outcome executionOutcome) {
		wavePending[outcome.wave]--
		if outcome.err != nil {
			if firstErr == nil {
				firstErr = outcome.err
			}
		} else {
			absorbExecution(outcome)
		}
		if wavePending[outcome.wave] == 0 {
			delete(waveRoutes, outcome.wave)
			delete(wavePending, outcome.wave)
		}
	}

loop:
	for {
		if ctxErr == nil && !stopping() {
			if err := contextErr(ctx); err != nil {
				ctxErr = err
			}
		}

		dispatched := false
		if !stopping() && len(queue) > 0 && inFlight < limits.MaxParallel {
			remaining := limits.MaxParallel - inFlight
			ready, blocked := takeReadyActivations(queue, completedTeams, failedTeams, defs.Flow)
			ready, deferred := limitActivations(ready, remaining)
			queue = append(deferred, blocked...)
			if len(ready) == 0 && len(queue) == 0 && inFlight == 0 {
				// Activations whose dependencies failed are intentionally
				// discarded. Their work cannot be executed with valid inputs;
				// the Team that activated the failed one receives the original
				// TeamFailureReport instead. Do not turn this normal failure propagation into a
				// generic "activation graph cannot make progress" error.
				break loop
			}
			if len(ready) > 0 {
				// Per-turn count: teamTurns accumulated inside this FlowTurn only.
				// The same limit is counted over the whole session on the mailbox
				// path (scheduler.runMessageTurn), because there every round is a
				// separate turn and a per-turn counter would never trip.
				for _, act := range ready {
					pair := activationPair(act)
					activationCounts[pair]++
					recentActivations = append(recentActivations, pair)
				}
				if len(recentActivations) > recentActivationWindow {
					recentActivations = recentActivations[len(recentActivations)-recentActivationWindow:]
				}
				if teamTurns+len(ready) > limits.MaxTeamTurns {
					limitErr = &limitError{
						Name:     "max_team_turns",
						Value:    limits.MaxTeamTurns,
						Observed: teamTurns + len(ready),
						TopPairs: topActivationPairs(activationCounts),
						Recent:   recentActivations,
						Detail:   "usually a routing cycle; raise settings.json runtime.max_team_turns only if the hand-offs are legitimate",
					}
					logging.Error("flow turn exceeded max team turns", map[string]any{
						"flow_session_id": session.ID,
						"flow_turn_id":    turn.ID,
						"activated":       limitErr.Observed,
						"top_pairs":       limitErr.TopPairs,
						"recent":          limitErr.Recent,
						"error":           limitErr.Error(),
					})
				} else {
					teamTurns += len(ready)
					records := append([]types.SharedRecord(nil), allRecords...)
					wave := nextWave
					nextWave++
					wavePending[wave] = len(ready)
					for _, current := range ready {
						seq := nextSeq
						nextSeq++
						inFlight++
						go func(seq, wave int, current activation, records []types.SharedRecord) {
							// One Team runs one round at a time across every turn of the
							// session: two parallel turns routed into the same Team must
							// queue for its execution slot instead of interleaving.
							if acquireErr := r.acquireTeamSlot(ctx, session.ID, current.teamID, current.sessionSeq); acquireErr != nil {
								done <- executionOutcome{seq: seq, wave: wave, execution: teamExecution{activation: current}, err: acquireErr}
								return
							}
							defer r.clearTeamBusySeq(session.ID, current.teamID, current.sessionSeq)
							execution, executionErr := r.executeTeamTurn(
								ctx,
								defs,
								session,
								turn,
								current,
								input,
								records,
								scopeSince,
								blocks,
							)
							done <- executionOutcome{seq: seq, wave: wave, execution: execution, err: executionErr}
						}(seq, wave, current, records)
					}
					dispatched = true
				}
			}
		}

		if stopping() && inFlight == 0 {
			break loop
		}
		if dispatched {
			continue
		}
		if !stopping() && inFlight == 0 {
			if len(queue) == 0 {
				rebuildResult()
				result.Turn.Next = resolvedRoute
				result.Turn.RecordIDs = recordIDs(result.Records)
				// A turn that dispatched work into the background records that
				// fact before finishing. The terminal status is deliberately not
				// changed: a dispatch turn ends waiting_input like any other, so
				// the session stays continuable. Recording here as well as after
				// the loop is safe: the guard makes it idempotent, so a wait-case
				// exit records it once and a plain fall-through records it once.
				recordDispatched()
				if pendingFailure != nil && !hasWaitApproval && !hasWaitTool {
					// A pending failure is only fatal when this turn dispatched no
					// work of its own: a retry that started is a success with a
					// failed attempt behind it.
					if r.turnDispatchedWork(ctx, session.ID, startingTeam, result.TeamResults, turn.StartedAt) {
						logging.Info("pending failure downgraded: this turn dispatched work", map[string]any{
							"flow_session_id": session.ID,
							"flow_turn_id":    turn.ID,
							"error":           pendingFailure.Error(),
						})
					} else {
						// The work this turn was woken to collect did not happen. Ending
						// "waiting_input" with the model's narration would tell the user
						// the request succeeded; the turn ends failed and the answer slot
						// stays empty, with the reason in Error.
						// Replace the model's narration with a sentence that states the
						// failure. Leaving it empty would make the failure live only in
						// the error field, which a client that renders replies never
						// shows.
						result.Reply = failureReply(pendingFailure)
						result.FinalReply = result.Reply
						logging.Error("flow turn failed on dispatched work", map[string]any{
							"flow_session_id": session.ID,
							"flow_turn_id":    turn.ID,
							"error":           pendingFailure.Error(),
						})
						return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, pendingFailure)
					}
				}
				// A dispatch the engine refused or that failed is a failed request,
				// even when the model narrates it as done. Marking the turn failed is
				// what lets a client show the reason instead of a confident summary of
				// work that never ran. Only when nothing at all succeeded: a retry that
				// worked is a success with a failed attempt behind it.
				if !hasWaitApproval && !hasWaitTool {
					if reasons, noneSucceeded := failedTeamCalls(result.TeamResults); noneSucceeded && len(reasons) > 0 {
						failure := fmt.Errorf("dispatched work did not run: %s", strings.Join(reasons, "; "))
						result.Reply = failureReply(failure)
						result.FinalReply = result.Reply
						logging.Error("flow turn failed on dispatched work", map[string]any{
							"flow_session_id": session.ID,
							"flow_turn_id":    turn.ID,
							"error":           failure.Error(),
						})
						return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, failure)
					}
				}
				switch {
				case hasWaitApproval:
					return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionWaitingApproval, nil)
				case hasWaitTool:
					return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionWaitingTool, nil)
				case hasWaitInput:
					return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionIdle, nil)
				}
				break loop
			}
			progressErr := errors.New("flow activation graph cannot make progress")
			logging.Error("flow activation graph cannot make progress", map[string]any{
				"flow_session_id": session.ID,
				"flow_turn_id":    turn.ID,
				"error":           progressErr.Error(),
			})
			rebuildResult()
			result.Turn.Next = resolvedRoute
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, progressErr)
		}
		if inFlight == 0 {
			break loop
		}
		if ctxErr != nil {
			inFlight--
			absorb(<-done)
			if inFlight == 0 {
				flushHeld()
			}
			continue
		}
		select {
		case outcome := <-done:
			inFlight--
			absorb(outcome)
			if inFlight == 0 {
				flushHeld()
			}
		case <-ctxDone:
			if ctxErr == nil {
				ctxErr = contextErr(ctx)
			}
		}
	}

	rebuildResult()
	result.Turn.Next = resolvedRoute
	if ctxErr != nil {
		return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, ctxErr)
	}
	if firstErr != nil {
		logging.ErrorUnlessCancelled(firstErr, "team turn execution failed", map[string]any{
			"flow_session_id": session.ID,
			"flow_turn_id":    turn.ID,
		})
		return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, firstErr)
	}
	if routeFailure != nil {
		// A cancelled call surfaces here as a route failure whose reason is
		// text ("call \"x\": llm chat: context canceled"), so the cancel has to
		// be recognised by text or it is recorded as an incident.
		logging.ErrorUnlessCancelled(routeFailure, "flow route failure", map[string]any{
			"flow_session_id": session.ID,
			"flow_turn_id":    turn.ID,
		})
		status := types.SessionFailed
		if logging.IsCancellation(routeFailure) {
			status = types.SessionCancelled
		}
		return r.finishTurn(ctx, withDeliveries(result, deliveries), status, routeFailure)
	}
	if limitErr != nil {
		return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, limitErr)
	}

	result.Turn.RecordIDs = recordIDs(result.Records)
	recordDispatched()
	// A normally finished FlowTurn stays continuable: the session lifecycle
	// is a runtime decision, not a Flow configuration.
	return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionIdle, nil)
}

// callerTeamOf returns the caller that dispatched the work a wake-up drains,
// or "" when the wake-up starts at a Team nobody activated (the entry Team).
func callerTeamOf(initial []activation) string {
	for _, a := range initial {
		if a.callerTeam != "" {
			return a.callerTeam
		}
	}
	return ""
}

type activation struct {
	teamID string
	// callerTeam is the Team whose routing triggered this activation. It
	// changes every time the Team is reached again, including when a Team it
	// activated returns to it.
	callerTeam string
	// activator is the Team that activated teamID. It is fixed when teamID is
	// activated and is where the Team's result, failure and escalation go. Empty
	// means nothing activated it: it is the Flow's entry, so there is no one to
	// return to.
	activator string
	force     bool
	// userStarted marks an activation a person typed into the session (as
	// opposed to a dispatch from another Team). Only user-started direct tasks
	// notify subscribed Teams when they finish; a Team tool result already has
	// its own delivery to the activator.
	userStarted bool
	attempt     int
	recoveryOf  string
	// sessionSeq is the isolated instance ordinal. 0 means the shared
	// session, so a route activation (which carries no ord) cannot silently
	// run a Team whose binding asks for one instance per task.
	sessionSeq int
	// taskKey and taskContextID are the task identity of an isolated dispatch.
	// They are empty for shared activations.
	taskKey       string
	taskContextID string
	// taskDepth is the nesting depth inside the task context (shared
	// dispatchers start at 1).
	taskDepth int
	// authorization is the frozen permission of the task (nil for shared
	// sessions and for tasks dispatched without a grant).
	authorization *types.AuthorizationGrant
	// subscriptions are the sources whose events belong to this task.
	subscriptions []string
	// dispatchCount counts this round; reopenCount counts how often a closed
	// instance was reused. Both are bookkeeping for the caller, not gates.
	dispatchCount int
	reopenCount   int
	reopened      bool
	// dispatchedBy is the instance that handed this task over. Ownership is
	// fixed to it: continue/close/reopen are refused for everybody else.
	dispatchedBy *types.TeamSessionRef
	// dispatchParams are the values the caller handed over with this dispatch:
	// command calls template them as ${dispatch.<key>} and the prompt lists them.
	dispatchParams map[string]string
	// carriedRecords are Flow records the dispatcher named explicitly with the
	// Team tool; they are readable by the callee without being declared in its
	// binding inputs.
	carriedRecords []types.SharedRecord
	// trigger is the external event identity an event turn was started by, so
	// the turn-origin block can name the source and type the model sees.
	trigger            *types.TriggerInfo
	resumeCallID       string
	resumeCheckpointID string
	resumeInput        string
	resumeCallTurnID   string
	resumeTaskID       string
	resumeApprovalID   string
	resumeApproval     *types.HITLResponse
	resumeResults      map[string]types.CallResult
	resumeCalls        map[string]types.TeamCallResume
	// taskSlot is the active-instance reservation taken by the ceiling check.
	// It is released when executeTeamTurn writes the instance's created event
	// (or on failure), keeping active + pending <= max_active_team_sessions.
	taskSlot *taskSlotReservation
}

type teamExecution struct {
	activation activation
	binding    types.FlowTeamBinding
	session    types.TeamSession
	result     types.TeamTurnResult
	next       *types.Route
}

func takeReadyActivations(
	queue []activation,
	completed map[string]bool,
	failed map[string]bool,
	flow types.Flow,
) ([]activation, []activation) {
	ready := make([]activation, 0, len(queue))
	blocked := make([]activation, 0, len(queue))
	for _, current := range queue {
		binding, ok := flow.Teams[current.teamID]
		if current.force || !ok {
			// A forced activation is an explicit resume/recovery request and
			// is allowed to bypass dependency state. Ordinary queued work is
			// never allowed to run after a failed dependency.
			ready = append(ready, current)
			continue
		}
		if dependenciesFailed(current.teamID, failed, flow) {
			continue
		}
		if dependenciesCompleted(binding.DependsOn, completed) {
			ready = append(ready, current)
			continue
		}
		blocked = append(blocked, current)
	}
	return ready, blocked
}

func dependenciesFailed(teamID string, failed map[string]bool, flow types.Flow) bool {
	visiting := make(map[string]bool)
	var visit func(string) bool
	visit = func(current string) bool {
		if failed[current] {
			return true
		}
		if visiting[current] {
			return false
		}
		visiting[current] = true
		defer delete(visiting, current)

		binding, ok := flow.Teams[current]
		if !ok {
			return false
		}
		for _, dependency := range binding.DependsOn {
			if visit(dependency) {
				return true
			}
		}
		return false
	}
	return visit(teamID)
}

func limitActivations(items []activation, max int) ([]activation, []activation) {
	if max <= 0 || len(items) <= max {
		return items, nil
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].teamID == items[j].teamID {
			return items[i].attempt < items[j].attempt
		}
		return items[i].teamID < items[j].teamID
	})
	return items[:max], items[max:]
}

// executeTeamTurn resolves one activation to a Team and runs it. defs is the
// turn's snapshot: it supplies both the flow binding and the Team definition,
// so the routing that put this activation on the queue and the Team it now
// runs are guaranteed to come from the same generation. This runs inside the
// turn's parallel batch, so it must not re-read the store.
// teamSessionID derives a Team instance id. Shared sessions keep the
// historical two-part id (so existing transcripts and state files still
// resolve); isolated sessions append their ordinal, which is what makes two
// tasks of the same Team independent.
func teamSessionID(flowSessionID, teamID string, seq int) string {
	if seq > 0 {
		return fmt.Sprintf("%s:%s:%d", flowSessionID, teamID, seq)
	}
	return fmt.Sprintf("%s:%s", flowSessionID, teamID)
}
