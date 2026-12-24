package flow

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/heron-ai/heron-engine/internal/agent"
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
			if limitErr := r.checkTaskLimits(ctx, session.ID, plan, defs.Limits.WithDefaults(),
				"close finished tasks with TeamSession(action=close) before dispatching more"); limitErr != nil {
				return types.TeamCallOutcome{
					Status:  "failed",
					Error:   limitErr.Error(),
					TaskKey: spec.TaskKey,
				}, nil
			}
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
		message := fmt.Sprintf("team %q finished without calling any tool, so it did not do the work", spec.TeamID)
		execution.result.Error = message
		r.publishDispatchedTaskSummary(ctx, session, flowTurn, execution)
		return failedOutcome(message, true), nil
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
func (r *Runtime) ListTeams(ctx context.Context, spec types.TeamCatalogSpec) ([]types.TeamCatalogEntry, error) {
	if spec.FlowSessionID == "" {
		return nil, fmt.Errorf("team catalog requires a flow session")
	}
	if _, err := r.loadSession(ctx, spec.FlowSessionID); err != nil {
		return nil, err
	}
	defs := r.definitions.Snapshot()
	if _, ok := defs.Flow.Teams[spec.CallerTeam]; !ok {
		return nil, fmt.Errorf("team %q is not configured in flow", spec.CallerTeam)
	}
	targets := effectiveAllowedTeams(defs.Flow, spec.CallerTeam)
	entries := make([]types.TeamCatalogEntry, 0, len(targets))
	for _, target := range targets {
		targetBinding, ok := defs.Flow.Teams[target]
		if !ok {
			continue
		}
		entry := types.TeamCatalogEntry{
			TeamID:    target,
			Receives:  receivesOf(targetBinding.Inputs),
			Lifecycle: string(targetBinding.EffectiveLifecycle()),
		}
		if team, found := defs.Teams[targetBinding.TeamID]; found {
			entry.Responsibility = teamResponsibility(team)
			entry.Produces = team.Output.Record
			entry.OutputDescription = strings.TrimSpace(team.Output.Description)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// effectiveAllowedTeams resolves a binding's reachable targets. A binding that
// declares no can_activate is unrestricted: every Team in the Flow except the
// user_only entrances, which the Team tool must never reach. The catalog and
// the Agent's Team tool enum both read this list, so what the model can see and
// what the runtime allows cannot drift apart.
func effectiveAllowedTeams(flow types.Flow, caller string) []string {
	binding, ok := flow.Teams[caller]
	if !ok {
		return nil
	}
	if len(binding.CanActivate) > 0 {
		return append([]string(nil), binding.CanActivate...)
	}
	names := make([]string, 0, len(flow.Teams))
	for name, target := range flow.Teams {
		if target.UserOnly {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// callerVisibleRecordNames lists the Flow records a Team may read or produce:
// the names declared in its binding inputs plus its own Team output record.
func callerVisibleRecordNames(defs *types.Definitions, caller string) map[string]struct{} {
	visible := make(map[string]struct{})
	if defs == nil {
		return visible
	}
	binding, ok := defs.Flow.Teams[caller]
	if !ok {
		return visible
	}
	for _, name := range binding.Inputs.FlowRecords {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			visible[trimmed] = struct{}{}
		}
	}
	for _, input := range binding.Inputs.Records {
		if trimmed := strings.TrimSpace(input.Record); trimmed != "" {
			visible[trimmed] = struct{}{}
		}
	}
	if team, ok := defs.Teams[binding.TeamID]; ok {
		if output := strings.TrimSpace(team.Output.Record); output != "" {
			visible[output] = struct{}{}
		}
	}
	return visible
}

// resolveCarriedRecords resolves record names a dispatch carries to the latest
// active revision of each named Flow record. Any name outside the caller's
// visible set, or with no active record, is returned in unknown.
func resolveCarriedRecords(records []types.SharedRecord, names []string, visible map[string]struct{}) ([]types.SharedRecord, []string) {
	latestRevision := make(map[string]int, len(records))
	for index, record := range records {
		latestRevision[record.RecordID] = index
	}
	byName := make(map[string]types.SharedRecord)
	for index, record := range records {
		if latestRevision[record.RecordID] != index {
			continue
		}
		if record.Status != "" && record.Status != types.RecordActive {
			continue
		}
		if existing, ok := byName[record.Name]; !ok || record.CreatedAt.After(existing.CreatedAt) {
			byName[record.Name] = record
		}
	}
	carried := make([]types.SharedRecord, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	var unknown []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		seen[name] = struct{}{}
		if _, ok := visible[name]; !ok {
			unknown = append(unknown, name)
			continue
		}
		record, ok := byName[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		carried = append(carried, record)
	}
	return carried, unknown
}

func sortedStringSet(set map[string]struct{}) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// withCarriedRecords adds dispatch-carried records to the binding-selected set;
// a carried record wins over a same-id or same-name record from the binding.
func withCarriedRecords(selected, carried []types.SharedRecord) []types.SharedRecord {
	if len(carried) == 0 {
		return selected
	}
	ids := make(map[string]struct{}, len(carried))
	names := make(map[string]struct{}, len(carried))
	for _, record := range carried {
		if record.RecordID != "" {
			ids[record.RecordID] = struct{}{}
		}
		if record.Name != "" {
			names[record.Name] = struct{}{}
		}
	}
	out := make([]types.SharedRecord, 0, len(selected)+len(carried))
	for _, record := range selected {
		if record.RecordID != "" {
			if _, ok := ids[record.RecordID]; ok {
				continue
			}
		}
		if record.Name != "" {
			if _, ok := names[record.Name]; ok {
				continue
			}
		}
		out = append(out, record)
	}
	out = append(out, carried...)
	return out
}

// receivesOf lists what a binding lets the target read, using the same words the
// configuration uses so a caller can match it against what it just produced.
func receivesOf(inputs types.InputSpec) []string {
	receives := make([]string, 0, len(inputs.FlowRecords)+1)
	if inputs.UserMessage {
		receives = append(receives, "user_message")
	}
	receives = append(receives, inputs.FlowRecords...)
	return receives
}

// teamResponsibility returns the Team's own statement of what it does. Calls are
// a map, so the smallest id wins: the entry call is the one that describes the
// Team, and this keeps the answer stable across runs.
func teamResponsibility(team types.Team) string {
	if strings.TrimSpace(team.Goal) != "" {
		return strings.TrimSpace(team.Goal)
	}
	ids := make([]string, 0, len(team.Calls))
	for id := range team.Calls {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		call := team.Calls[id]
		if text := strings.TrimSpace(call.Responsibility); text != "" {
			return text
		}
	}
	return ""
}

// teamSlotPollInterval is how often a waiting dispatch re-checks the slot. The
// holder clears it in a defer, so the wait ends within one interval of the
// previous round finishing.
const teamSlotPollInterval = 200 * time.Millisecond

// teamSettlePollInterval and teamSettlePollMaxInterval pace the settle wait.
// The wait itself has no deadline: a callee that handed work further down is
// allowed to take as long as the work takes. Each poll re-reads the task store
// and the event log, so the interval backs off instead of running at a fixed
// rate for hours.
const (
	teamSettlePollInterval    = 500 * time.Millisecond
	teamSettlePollMaxInterval = 10 * time.Second
)

// acquireTeamSlot takes the Team instance's execution slot, waiting for it when
// it is held.
//
// Refusing the second dispatch was the wrong shape for every path that reaches
// here: the work was real, it just had to happen after the round in flight. The
// caller saw "team X is already running in this session" and reported the task
// as failed, while the previous round went on to finish and the retry succeeded
// — one turn marked failed for work that was done. Waiting is what a queue looks
// like from the caller's side, and the caller is already asynchronous (a durable
// task or a mailbox wake-up), so nothing is held up by it. There is no deadline
// on the wait: a round that runs for an hour is normal for long-horizon work,
// and only cancellation ends the wait early.
func (r *Runtime) acquireTeamSlot(ctx context.Context, sessionID, teamID string, seq int) error {
	if r.tryMarkTeamBusySeq(sessionID, teamID, seq) {
		return nil
	}
	poll := time.NewTicker(teamSlotPollInterval)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
			if r.tryMarkTeamBusySeq(sessionID, teamID, seq) {
				return nil
			}
		}
	}
}

// awaitTeamSettlement waits until the callee stops dispatching and returns what
// it finally concluded.
//
// The callee's follow-up turns are started by the result callback, not by this
// goroutine, so there is nothing to join on: poll the callee's own pending calls
// and read its last conclusion from the event stream when they clear.
//
// There is no wall-clock bound on this wait. A deadline here is a guess about
// how long the downstream work takes, and a wrong guess does not fail loudly —
// it hands the caller the callee's "still working" receipt as if it were the
// answer. The wait ends when the conclusion lands or when ctx is cancelled.
func (r *Runtime) awaitTeamSettlement(ctx context.Context, sessionID, teamID string) *types.TeamCallOutcome {
	// What the callee had said before we started waiting. Clearing its pending
	// call is not enough: that happens the instant the downstream task finishes,
	// and the callee still has to run the turn that concludes. Comparing against
	// this baseline is how we tell "it answered" from "it is about to answer".
	baseline, baselineSeq, _ := r.lastTeamReplyEvent(ctx, sessionID, teamID)
	interval := teamSettlePollInterval
	for {
		// This dispatch's own round is over; it is only waiting for downstream
		// to settle. If a task queued behind it can take the instance slot, hand
		// it over and stop waiting: a message that arrived mid-flight must not
		// wait for the whole downstream chain, and the next conclusion belongs
		// to that task, not to this dispatch. Checked every poll because the
		// queued task may arrive after the wait started.
		if yield := agent.InstanceSlotYielderFromContext(ctx); yield != nil && yield() {
			logging.Info("team call settlement wait yielded to queued task", map[string]any{
				"flow_session_id": sessionID,
				"team_id":         teamID,
			})
			// A distinct status keeps the receipt distinguishable from a
			// conclusion: the caller must not treat the callee's own round
			// reply as the settled answer.
			return &types.TeamCallOutcome{Status: "dispatched", Reply: baseline}
		}
		if !r.hasPendingTeamCallFrom(ctx, sessionID, teamID) {
			reply, seq, ok := r.lastTeamReplyEvent(ctx, sessionID, teamID)
			if ok && (reply != baseline || seq > baselineSeq) {
				return &types.TeamCallOutcome{Status: "done", Reply: reply}
			}
			if !ok && baseline == "" {
				return nil
			}
			// Pending cleared but the conclusion has not landed yet: the callee
			// is running its follow-up turn. Keep waiting instead of handing back
			// the dispatch receipt. The conclusion is imminent now, so check at
			// the initial rate rather than the backed-off one.
			interval = teamSettlePollInterval
		}
		select {
		case <-ctx.Done():
			logging.Info("team call wait cancelled", map[string]any{
				"flow_session_id": sessionID,
				"team_id":         teamID,
			})
			return nil
		case <-time.After(interval):
		}
		if interval < teamSettlePollMaxInterval {
			interval *= 2
			if interval > teamSettlePollMaxInterval {
				interval = teamSettlePollMaxInterval
			}
		}
	}
}

// pendingCallIDs lists the calls this Team dispatched that have not come back,
// keyed by the call that dispatched them. A call id is what a record carries, so
// this is the granularity a progress line needs: one Team may hold a finished
// call and a dispatched one at the same time, and only the second is a progress
// line (fs_sample_session).
func (r *Runtime) pendingCallIDs(ctx context.Context, sessionID, callerTeam string) map[string]bool {
	pending := make(map[string]bool)
	if r.tasks == nil || sessionID == "" {
		return pending
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return pending
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if caller, _ := task.Arguments["caller_team"].(string); caller != callerTeam {
			continue
		}
		callID, _ := task.Arguments["call_id"].(string)
		pending[callID] = true
	}
	return pending
}

// callIsPending answers whether a record produced by this call is still waiting
// for the work behind it. An empty call id falls back to "this Team has
// something in flight": records written before call ids were stored carry none,
// and reading them as conclusions is the mistake this exists to prevent.
func callIsPending(pending map[string]bool, callID string) bool {
	if len(pending) == 0 {
		return false
	}
	if callID == "" {
		return true
	}
	return pending[callID]
}

// hasPendingTeamCallFrom reports whether this Team still has a call in flight.
func (r *Runtime) hasPendingTeamCallFrom(ctx context.Context, sessionID, callerTeam string) bool {
	return len(r.pendingCallIDs(ctx, sessionID, callerTeam)) > 0
}

// hasPendingTeamCallSince reports whether the Team still has a call in flight
// that was started at or after since. An empty since means every pending call
// counts.
func (r *Runtime) hasPendingTeamCallSince(ctx context.Context, sessionID, callerTeam string, since time.Time) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if caller, _ := task.Arguments["caller_team"].(string); caller != callerTeam {
			continue
		}
		if !since.IsZero() && !task.CreatedAt.IsZero() && task.CreatedAt.Before(since) {
			continue
		}
		return true
	}
	return false
}

// lastTeamReplyEvent reads the Team's most recent conclusion from the event
// stream together with the sequence of the event that carried it. The sequence
// is what tells "a new conclusion landed" even when the text repeats the
// previous one: a callee that answers in the same words twice would otherwise
// look like it never answered at all.
//
// The conclusion is the team turn's own event (session.team_turn.ended, carried
// under team_result.reply). session.turn.ended is the flow turn's event and
// belongs to the team that drove that turn, so reading it matched the caller's
// reply and never saw the callee conclude; records written before the team
// turn event existed are still read when they name the Team.
func (r *Runtime) lastTeamReplyEvent(ctx context.Context, sessionID, teamID string) (string, int64, bool) {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return "", 0, false
	}
	reply := ""
	seq := int64(0)
	for _, event := range events {
		text := ""
		switch event.Type {
		case types.EventTeamTurnEnded:
			if event.TeamID != teamID {
				continue
			}
			if value, ok := mailboxResultReply(event.Payload); ok {
				text = value
			} else {
				text = payloadString(event.Payload, "reply")
			}
		case types.EventFlowTurnEnded:
			if event.TeamID == "" || event.TeamID != teamID {
				continue
			}
			text = payloadString(event.Payload, "reply")
		default:
			continue
		}
		if strings.TrimSpace(text) != "" {
			reply = text
			seq = event.Seq
		}
	}
	return reply, seq, reply != ""
}

// lastTeamReply reads the Team's most recent conclusion from the event stream.
func (r *Runtime) lastTeamReply(ctx context.Context, sessionID, teamID string) (string, bool) {
	reply, _, ok := r.lastTeamReplyEvent(ctx, sessionID, teamID)
	return reply, ok
}

// logTeamCallFrame records one step of a call's lifecycle.
//
// The settle-wait is invisible from the outside: a caller cannot tell "the
// callee is still working" from "the callee answered immediately". Without these
// lines the only way to diagnose it is to guess and re-run a four-minute
// conversation.
func logTeamCallFrame(event, caller, callee string, extra map[string]any) {
	fields := map[string]any{"caller": caller, "callee": callee}
	for key, value := range extra {
		fields[key] = value
	}
	logging.Info(event, fields)
}

// totalToolCalls counts the tool calls a Team made across its calls.
func totalToolCalls(result types.TeamTurnResult) int {
	total := 0
	for _, call := range result.CallResults {
		total += call.ToolCalls
	}
	return total
}

// firstCallFailure names the first call that failed, in call-id order so the
// same run always reports the same one. A batch whose calls failed before any
// agent ran leaves no reply to explain itself, and the failed call's error is
// the only thing that says why.
func firstCallFailure(results map[string]types.CallResult) string {
	ids := make([]string, 0, len(results))
	for id := range results {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := strings.TrimSpace(results[id].Error); err != "" {
			return fmt.Sprintf("call %q: %s", id, err)
		}
	}
	return ""
}

// teamDeclaresTools reports whether any agent call of the given flow binding
// declares at least one tool. It is what separates "an execution team that said
// something instead of working" from "a team whose job is to answer", which the
// taskDispatch is the resolved identity of one isolated dispatch: which
// instance runs it, and how many rounds it has already taken.
type taskDispatch struct {
	sessionSeq    int
	dispatchCount int
	reopenCount   int
	reopened      bool
	created       bool
	depth         int
	taskContextID string
	taskSessions  map[string]struct{}
	authorization *types.AuthorizationGrant
	// dispatchedBy is the owner kept on the instance: a continuation by the
	// person in the session must not take ownership away from the dispatcher.
	dispatchedBy *types.TeamSessionRef
}

// resolveTaskDispatch finds the instance a task_key already owns, or allocates
// the next ordinal.
//
// Ownership is fixed to the dispatcher: another instance handing over the same
// key is refused instead of silently taking the task over. A closed instance is
// reused (reopened) rather than replaced, which is what keeps one business task
// in one conversation.
func (r *Runtime) resolveTaskDispatch(
	ctx context.Context,
	sessionID, teamID, taskKey string,
	dispatcher *types.TeamSessionRef,
) (taskDispatch, error) {
	// Allocating "the next ordinal" is a read-then-write over the event stream:
	// two dispatches from the same response read the same max and both pick
	// max+1, which makes the second instance collide with the first on its busy
	// key and get refused as "already running". The ordinal is a per-session
	// resource, so it is allocated under one lock.
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	if r.allocatedSeq == nil {
		r.allocatedSeq = make(map[string]int)
	}
	if dispatcher == nil || strings.TrimSpace(dispatcher.TeamSessionID) == "" {
		return taskDispatch{}, fmt.Errorf(
			"team %q uses lifecycle isolated; the caller instance is required to own the task", teamID)
	}
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return taskDispatch{}, err
	}
	latest := make(map[string]types.TeamSession)
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
			session, ok := decodeTeamSession(event.Payload)
			if !ok {
				continue
			}
			latest[session.ID] = session
		}
	}

	maxSeq := 0
	// Ordinals allocated a moment ago may not be in the stream yet: the instance
	// this call allocated is written after the lock is released. Without this
	// floor, the next dispatch reads the same max and picks the same number.
	if allocated := r.allocatedSeq[sessionID]; allocated > maxSeq {
		maxSeq = allocated
	}
	dispatcherDepth := 0
	dispatcherContext := ""
	taskSessions := make(map[string]struct{})
	var match *types.TeamSession
	for _, session := range latest {
		if session.TaskKey == taskKey && session.IsIsolated() {
			taskSessions[session.ID] = struct{}{}
		}
		if session.TeamID != teamID || !session.IsIsolated() {
			continue
		}
		if session.SessionSeq > maxSeq {
			maxSeq = session.SessionSeq
		}
		if session.ID == dispatcher.TeamSessionID {
			dispatcherDepth = session.TaskDepth
			dispatcherContext = session.TaskContextID
		}
		if session.TaskKey != taskKey {
			continue
		}
		if session.DispatchedBy == nil || session.DispatchedBy.TeamSessionID != dispatcher.TeamSessionID {
			allowed := false
			if defs := r.definitions.Snapshot(); defs != nil && defs.Flow.AllowUserTaskContinue &&
				dispatcher != nil && dispatcher.TeamSessionID == sessionID {
				allowed = true
			}
			if !allowed {
				owner := ""
				if session.DispatchedBy != nil {
					owner = session.DispatchedBy.TeamSessionID
				}
				return taskDispatch{}, fmt.Errorf(
					"task %q is owned by %q; only its dispatcher may continue it", taskKey, owner)
			}
		}
		copied := session
		match = &copied
	}

	if match == nil {
		next := maxSeq + 1
		r.allocatedSeq[sessionID] = next
		return taskDispatch{
			sessionSeq:    next,
			dispatchCount: 1,
			created:       true,
			depth:         dispatcherDepth + 1,
			// A sub-task belongs to the dispatcher's task context; a Task
			// dispatched by a shared instance roots a new one (set later
			// from its own id).
			taskContextID: dispatcherContext,
			taskSessions:  taskSessions,
		}, nil
	}
	plan := taskDispatch{
		sessionSeq:    match.SessionSeq,
		dispatchCount: match.DispatchCount + 1,
		reopenCount:   match.ReopenCount,
		depth:         match.TaskDepth,
		taskContextID: match.TaskContextID,
		taskSessions:  taskSessions,
		authorization: match.Authorization,
		dispatchedBy:  match.DispatchedBy,
	}
	if match.Status == types.SessionClosed {
		plan.reopened = true
		plan.reopenCount = match.ReopenCount + 1
	}
	return plan, nil
}

// resolveUserDispatch is resolveTaskDispatch for a message a person sent: the
// Flow session itself is the dispatcher, which is what makes an instance a
// person started theirs to continue and to close.
func (r *Runtime) resolveUserDispatch(ctx context.Context, sessionID, teamID, taskKey string) (taskDispatch, error) {
	return r.resolveTaskDispatch(ctx, sessionID, teamID, taskKey, &types.TeamSessionRef{TeamSessionID: sessionID})
}

// instanceSeqOf returns the ordinal of the instance taskKey already owns under
// teamID in this session. 0 means no such instance: a task_key nobody has run yet
// is a new instance, whose busy key is still free.
func (r *Runtime) instanceSeqOf(ctx context.Context, sessionID, teamID, taskKey string) int {
	if strings.TrimSpace(taskKey) == "" {
		return 0
	}
	instances, err := r.loadTeamInstances(ctx, sessionID)
	if err != nil {
		return 0
	}
	for _, instance := range instances[teamID] {
		if instance.IsIsolated() && instance.TaskKey == taskKey {
			return instance.SessionSeq
		}
	}
	return 0
}

// userActivation builds the activation for a message a person sent at target.
// A shared target is one activation of the Team; an isolated one is the
// instance its task_key names, resolved here so the instance's identity — seq,
// task context, dispatcher — is settled once instead of on each path that runs
// or queues the message.
func (r *Runtime) userActivation(ctx context.Context, sessionID, target, taskKey string, force bool) (activation, error) {
	if !r.isolatedBinding(target) {
		return activation{teamID: target, force: force, userStarted: true}, nil
	}
	plan, err := r.resolveUserDispatch(ctx, sessionID, target, taskKey)
	if err != nil {
		return activation{}, err
	}
	if plan.created {
		defs := r.definitions.Snapshot()
		if limitErr := r.checkTaskLimits(ctx, sessionID, plan, defs.Limits.WithDefaults(),
			"close a finished task before starting another"); limitErr != nil {
			return activation{}, limitErr
		}
	}
	owner := plan.dispatchedBy
	if owner == nil {
		owner = &types.TeamSessionRef{TeamSessionID: sessionID}
	}
	return activation{
		teamID:        target,
		force:         force,
		userStarted:   true,
		sessionSeq:    plan.sessionSeq,
		taskKey:       taskKey,
		taskContextID: plan.taskContextID,
		taskDepth:     plan.depth,
		authorization: plan.authorization,
		dispatchedBy:  owner,
		dispatchCount: plan.dispatchCount,
		reopenCount:   plan.reopenCount,
		reopened:      plan.reopened,
	}, nil
}

// checkTaskLimits enforces the per-session ceilings on a new instance. hint says
// what to do about the active-instance ceiling: the Team tool closes tasks with
// TeamSession(action=close), which a person cannot call.
func (r *Runtime) checkTaskLimits(ctx context.Context, sessionID string, plan taskDispatch, limits types.RuntimeLimits, hint string) error {
	active, err := r.activeTaskCount(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("count active task instances: %v", err)
	}
	if active >= limits.MaxActiveTeamSessions {
		return fmt.Errorf("session already has %d active task instances (limit %d); %s",
			active, limits.MaxActiveTeamSessions, hint)
	}
	if plan.depth > limits.MaxTaskContextDepth {
		return fmt.Errorf("task nesting depth %d exceeds the limit %d; hand the work back to the parent task instead of nesting further",
			plan.depth, limits.MaxTaskContextDepth)
	}
	return nil
}

// no-tool-call failure rule must not treat the same way.
func teamDeclaresTools(defs *types.Definitions, bindingID string) bool {
	binding, ok := defs.Flow.Teams[bindingID]
	if !ok {
		return false
	}
	team, ok := defs.Teams[binding.TeamID]
	if !ok {
		return false
	}
	// A Team with no calls at all is a configuration error, not evidence that
	// it is answer-only. Keeping the old failure there avoids weakening the
	// guard for the case it was written for.
	if len(team.Calls) == 0 {
		return true
	}
	for _, call := range team.Calls {
		if call.Type != types.CallAgent {
			continue
		}
		agent, ok := defs.Agents[call.AgentID]
		if !ok {
			continue
		}
		if len(agent.Tools.Builtin) > 0 || len(agent.Tools.Custom) > 0 || len(agent.Tools.MCP) > 0 {
			return true
		}
	}
	return false
}
