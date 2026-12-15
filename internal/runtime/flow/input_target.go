package flow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/flowtarget"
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
	target, err := r.resolveTargetName(in.Team)
	if err != nil {
		return types.FlowTurnResult{}, err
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
	if r.targetBusy(sessionID, target) {
		// Queued, not judged. The mailbox exists for messages that arrive while a
		// turn is running, and whether this Team's dependency will have produced by
		// the time the message is served is a fact about the future: asking now
		// refuses exactly the case the mailbox was built for.
		return r.queueUserInput(ctx, session, in)
	}
	if err := r.checkNewTurnAllowed(ctx, session, target); err != nil {
		return types.FlowTurnResult{}, err
	}
	// Nothing is queued on this path: the turn starts inside this call, so a
	// target that cannot start has to be refused here, while the caller waits.
	if err := r.checkTargetDependencies(ctx, session, target); err != nil {
		return types.FlowTurnResult{}, err
	}
	persisted, err := r.persistContextBlocks(ctx, in.Blocks)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	return r.runTurnWithContext(ctx, session, deliveryText(in), persisted, target)
}

func (r *Runtime) submitUserInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	in = targetFromText(in)
	target, err := r.resolveTargetName(in.Team)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	// Only the Team this message belongs to makes it wait. A message for another
	// Team starts its own turn in parallel; the default target (entry Team) is
	// routed exactly as it is when nothing is running.
	busy := r.targetBusy(sessionID, target)
	if !busy {
		if err := r.checkNewTurnAllowed(ctx, session, target); err != nil {
			return types.FlowTurnResult{}, err
		}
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
	if r.teamTurnRunning(sessionID, target) {
		if r.steerUserInputFor(sessionID, target, message, blocks) {
			queued.Steered = true
			queued.Reply = userInputSteeredReply
			return queued, nil
		}
	}
	// The turn ended between the busy check and the hand-off: nobody else will
	// drain the message. The idle branch above is the only other starter, and it
	// was skipped because the Team looked busy.
	go r.drainQueuedInput(context.Background(), sessionID)
	return queued, nil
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
