package flow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ErrUnknownTargetTeam is returned when a message names a Team the current Flow
// does not bind. Callers surface it as a bad request: the message was addressed
// to something that does not exist, and retrying it unchanged cannot work.
var ErrUnknownTargetTeam = errors.New("unknown team target")

// TargetDependencyError reports a Team that cannot start yet because a Team it
// depends on has not produced anything in this session.
//
// It is a distinct type because the answer is actionable — run the dependency,
// or aim at a Team that stands alone — and because the alternative, silently
// starting at the target and letting it run against missing inputs, produces a
// turn that fails for a reason the user cannot see.
type TargetDependencyError struct {
	Team    string
	Missing string
}

func (e *TargetDependencyError) Error() string {
	return fmt.Sprintf("team %q needs %q to run first, and this session has no %q output yet",
		e.Team, e.Missing, e.Missing)
}

// HandleUserInput starts a turn for one message, optionally at a named Team.
func (r *Runtime) HandleUserInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	return r.handleUserInput(ctx, sessionID, in)
}

// SubmitUserInput accepts a message without running the turn inline.
func (r *Runtime) SubmitUserInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	return r.submitUserInput(ctx, sessionID, in)
}

func (r *Runtime) handleUserInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	done := trackTurn()
	defer done()

	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in = targetFromText(in)
	explicitTarget := strings.TrimSpace(in.Team) != "" || strings.TrimSpace(in.TaskKey) != "" || in.NewInstance
	in, shortcutReason, shortcut := r.resolveUserTaskShortcutWithReason(ctx, sessionID, in)
	target, err := r.resolveTargetName(in.Team)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in, err = r.prepareUserTarget(target, in)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	recordRouted := func() error {
		return r.appendUserInputRouted(ctx, sessionID, target, in, routeReasonFor(shortcut, shortcutReason, explicitTarget))
	}
	// A turn of this process is running for this Team: this is the queueing
	// case, and it has to be decided before the recovery check. That check reads
	// the event log, where "running right now" and "died mid-flight" look
	// identical except for the live index — and the index covers the flow turn,
	// not the team and call turns inside it, so a healthy turn read as an
	// unfinished execution and the second message was refused instead of queued.
	//
	// Only the Team the message is aimed at makes it wait: another Team's turn
	// is work in parallel, not something this message has to sit behind.
	if r.targetBusyFor(ctx, sessionID, target, in.TaskKey) {
		// Queued, not judged. The mailbox exists for messages that arrive while a
		// turn is running, and whether this Team's dependency will have produced by
		// the time the message is served is a fact about the future: asking now
		// refuses exactly the case the mailbox was built for.
		if err := recordRouted(); err != nil {
			return types.FlowTurnResult{}, err
		}
		return r.queueUserInput(ctx, session, in)
	}
	if err := r.checkNewTurnAllowed(ctx, session, target); err != nil {
		// An event cannot be refused the way a person's message is: the sender
		// has no one to tell. A session that cannot take a turn now keeps the
		// event in the mailbox and runs it once the state allows.
		if isExternalOrigin(in.Origin) {
			if err := recordRouted(); err != nil {
				return types.FlowTurnResult{}, err
			}
			return r.queueUserInput(ctx, session, in)
		}
		return types.FlowTurnResult{}, err
	}
	// Nothing is queued on this path: the turn starts inside this call, so a
	// target that cannot start has to be refused here, while the caller waits.
	if err := r.checkTargetDependencies(ctx, session, target); err != nil {
		return types.FlowTurnResult{}, err
	}
	if err := recordRouted(); err != nil {
		return types.FlowTurnResult{}, err
	}
	persisted, err := r.persistContextBlocks(ctx, in.Blocks)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	return r.runTurnWithContextOrigin(ctx, session, deliveryText(in), persisted, target, in.TaskKey, in.Origin, in.DispatchParams, in.Trigger)
}

func (r *Runtime) submitUserInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in = targetFromText(in)
	explicitTarget := strings.TrimSpace(in.Team) != "" || strings.TrimSpace(in.TaskKey) != "" || in.NewInstance
	in, shortcutReason, shortcut := r.resolveUserTaskShortcutWithReason(ctx, sessionID, in)
	target, err := r.resolveTargetName(in.Team)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in, err = r.prepareUserTarget(target, in)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	// Only the Team this message belongs to makes it wait. A message for another
	// Team starts its own turn in parallel; the default target (entry Team) is
	// routed exactly as it is when nothing is running.
	busy := r.targetBusyFor(ctx, sessionID, target, in.TaskKey)
	if !busy {
		if err := r.checkNewTurnAllowed(ctx, session, target); err != nil {
			if !isExternalOrigin(in.Origin) {
				return types.FlowTurnResult{}, err
			}
			// Same deal as the synchronous path: an event waits in the mailbox
			// instead of being dropped on a state it cannot argue with.
			busy = true
		}
	}
	if err := r.appendUserInputRouted(ctx, sessionID, target, in, routeReasonFor(shortcut, shortcutReason, explicitTarget)); err != nil {
		return types.FlowTurnResult{}, err
	}
	// Attachments are stored before the message is queued: the mailbox is a log,
	// and writing a whole base64 payload into it would keep a second copy of every
	// upload in the session history — while the archive under the workspace is
	// the one place a file is supposed to live.
	persisted, err := r.persistContextBlocks(ctx, in.Blocks)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in.Blocks = persisted
	blocks := withInputBlock(deliveryText(in), in.Blocks)
	message, queued, err := r.enqueueUserInput(ctx, session, in)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	if !busy {
		// Detached from the caller's context on purpose: the acceptance has
		// already been written, so cancelling the HTTP request must not cancel
		// the turn it just accepted.
		go r.drainQueuedInput(context.Background(), sessionID)
		return queued, nil
	}
	// Hand the message to the turn that is running for this Team: it is the one
	// the person is talking to, and its next model round reads the message.
	// Another Team's turn has no inbox for this target, so the message stays
	// queued and runs as its own turn once this Team is free.
	// Steering injects into the Agent loop that is running now, and that inbox
	// belongs to a Team rather than to one of its instances: an isolated
	// message has to wait for its own instance and be read from the mailbox,
	// which keeps its task_key.
	if in.Origin == "" || in.Origin == turnOriginUser {
		if !r.isolatedBinding(target) && r.teamTurnRunning(sessionID, target) {
			if r.steerUserInputFor(sessionID, target, message, blocks) {
				queued.Steered = true
				queued.Reply = userInputSteeredReply
				return queued, nil
			}
		}
	}
	// The turn ended between the busy check and the hand-off: nobody else will
	// drain the message. The idle branch above is the only other starter, and it
	// was skipped because the Team looked busy.
	go r.drainQueuedInput(context.Background(), sessionID)
	return queued, nil
}

// isolatedBinding reports whether the bound Team named target runs one instance
// per task, which is what makes a message name an instance instead of a Team.
func (r *Runtime) isolatedBinding(target string) bool {
	defs := r.definitions.Snapshot()
	if defs == nil {
		return false
	}
	binding, ok := defs.Flow.Teams[target]
	return ok && binding.EffectiveLifecycle().IsIsolated()
}

// prepareUserTarget settles which isolated instance a message addresses before
// anything decides whether to run or queue it. A person starting one gets the
// generated task_key immediately: the key has to exist on every path that stores
// or activates the message, and generating it after the queueing branch would
// leave the queued copy without one.
func (r *Runtime) prepareUserTarget(target string, in types.UserInput) (types.UserInput, error) {
	if !r.isolatedBinding(target) {
		in.TaskKey = ""
		in.NewInstance = false
		return in, nil
	}
	in.TaskKey = strings.TrimSpace(in.TaskKey)
	if in.TaskKey == "" {
		if !in.NewInstance {
			return in, fmt.Errorf(
				"team %q uses lifecycle isolated; name a task_key to continue one of its instances, or start a new one",
				target)
		}
		in.TaskKey = "user-" + newID("task")
	}
	return in, nil
}

// targetBusyFor reports whether a message aimed at target has to wait. An
// isolated message waits for its own instance only: another instance of the same
// Team running is a different execution, not a reason to hold it back.
func (r *Runtime) targetBusyFor(ctx context.Context, sessionID, target, taskKey string) bool {
	if !r.isolatedBinding(target) {
		if r.targetBusy(sessionID, target) {
			return true
		}
	} else {
		if seq := r.instanceSeqOf(ctx, sessionID, target, taskKey); seq > 0 && r.instanceBusy(sessionID, target, seq) {
			return true
		}
		if r.instanceTurnReserved(sessionID, target, taskKey) {
			return true
		}
	}
	// A dependency whose turn is still running may publish the record this
	// target is waiting for; starting now would fail a check that is a wait,
	// not a refusal.
	return r.dependencyBusyFor(ctx, sessionID, target, map[string]bool{})
}

func (r *Runtime) dependencyBusyFor(ctx context.Context, sessionID, target string, seen map[string]bool) bool {
	defs := r.definitions.Snapshot()
	if defs == nil {
		return false
	}
	binding, ok := defs.Flow.Teams[target]
	if !ok || len(binding.DependsOn) == 0 {
		return false
	}
	for _, dependency := range binding.DependsOn {
		if seen[dependency] {
			continue
		}
		seen[dependency] = true
		if r.targetBusy(sessionID, dependency) {
			return true
		}
		if r.dependencyBusyFor(ctx, sessionID, dependency, seen) {
			return true
		}
	}
	return false
}

// resolveTargetName maps the requested name onto a Flow-local binding.
//
// Empty means the entry Team, which is what every caller did before a message
// could name one. Only the name is judged here: it is the part a retry cannot
// fix, and the part that holds regardless of when the message actually runs.
func (r *Runtime) resolveTargetName(name string) (string, error) {
	defs := r.definitions.Snapshot()
	name = strings.TrimSpace(name)
	if name == "" {
		return entryTarget(defs), nil
	}
	if _, ok := defs.Flow.Teams[name]; !ok {
		return "", fmt.Errorf("%w: %q; available: %s", ErrUnknownTargetTeam, name, strings.Join(boundTargets(defs), ", "))
	}
	return name, nil
}

// checkTargetDependencies reports whether a Team's depends_on has published what
// it needs in this session.
//
// It runs when a turn is about to start, never when a message is accepted: a
// dependency that is still working is a wait, not a refusal, and the mailbox is
// where waits live.
func (r *Runtime) checkTargetDependencies(ctx context.Context, session types.FlowSession, name string) error {
	defs := r.definitions.Snapshot()
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	binding, ok := defs.Flow.Teams[name]
	if !ok || len(binding.DependsOn) == 0 {
		return nil
	}
	records, err := r.loadHistoricalFlowRecords(ctx, session.ID)
	if err != nil {
		return err
	}
	produced := make(map[string]bool, len(records))
	for _, record := range records {
		produced[record.Name] = true
	}
	for _, dependency := range binding.DependsOn {
		depBinding, ok := defs.Flow.Teams[dependency]
		if !ok {
			continue
		}
		team, ok := defs.Teams[depBinding.TeamID]
		if !ok {
			continue
		}
		record := strings.TrimSpace(team.Output.Record)
		if record == "" {
			// The dependency publishes nothing this check can look for. Starting
			// the target is still the best answer: the Team itself reads its
			// inputs and reports what it is missing.
			continue
		}
		if !produced[record] {
			return &TargetDependencyError{Team: name, Missing: record}
		}
	}
	return nil
}

// steerable reports whether a message aimed at target may join the turn that
// is running: only a turn that belongs to the same Team can take it, because
// steering injects into the Agent loop that is running right now.
func steerable(target string, runningTeams map[string]bool) bool {
	if len(runningTeams) == 0 {
		return false
	}
	return runningTeams[target]
}

// targetFromText fills the target from a leading "@name" when the caller did not
// name one explicitly.
//
// It lives in the runtime rather than in each transport because every entry point
// reads text: a client that cannot parse (a curl call, a chat bridge, a future
// front end) must still get the same meaning from the same message. An explicit
// Team field always wins — a client that knows where the message goes should not
// have its answer overridden by the prose.
func targetFromText(in types.UserInput) types.UserInput {
	if strings.TrimSpace(in.Team) != "" {
		return in
	}
	if name, _, ok := flowtarget.Cut(in.Text); ok {
		in.Team = name
	}
	return in
}

// deliveryText is what the Team reads. The target prefix is addressing, not
// content: leaving "@review" in the prompt makes every Team answer a question
// nobody asked.
func deliveryText(in types.UserInput) string {
	return flowtarget.Strip(in.Text)
}

func entryTarget(defs *types.Definitions) string {
	if defs == nil {
		return ""
	}
	return defs.Flow.EntryTeamID
}

func boundTargets(defs *types.Definitions) []string {
	if defs == nil {
		return nil
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// routeReasonFor names why a user message ended at its target: the shortcut's
// own reason, an explicit @target/task_key request, or the entry fallback.
func routeReasonFor(shortcut bool, shortcutReason string, explicit bool) string {
	if shortcut {
		return shortcutReason
	}
	if explicit {
		return "explicit_target"
	}
	return "entry"
}

func (r *Runtime) appendUserInputRouted(ctx context.Context, sessionID, target string, in types.UserInput, reason string) error {
	return r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventUserInputRouted,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{
			"target_team":  target,
			"task_key":     in.TaskKey,
			"new_instance": in.NewInstance,
			"reason":       reason,
		},
	})
}

// isExternalOrigin reports whether a turn was started by something other than
// a person or an internal wake-up: an external event, or a schedule.
func isExternalOrigin(origin string) bool {
	return origin == turnOriginEvent || origin == turnOriginSchedule
}

// originFromInput returns the turn origin a message asks for, defaulting to the
// user origin so an empty field keeps the historical behaviour.
func originFromInput(origin string) string {
	if strings.TrimSpace(origin) == "" {
		return turnOriginUser
	}
	return origin
}
