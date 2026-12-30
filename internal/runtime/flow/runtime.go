package flow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Runtime owns FlowSession and FlowTurn lifecycle for the new Flow/Team
// runtime. It does not know about Stage or Task.
//
// It carries no workspace root: every Agent's workspace is resolved once at
// config load by resolveWorkspace (internal/config/definitions.go), which
// inherits agent → team → flow. A root threaded down per turn from here
// could only shadow that resolution, so nothing in the runtime takes one.
type Runtime struct {
	// definitions is the defining store rather than a bare tree: a turn must
	// resolve against the definitions in force when that turn started, and a
	// new tree may be published between turns (an Agent creating definitions
	// mid-conversation). Each turn entry point takes one Snapshot and threads
	// it down; holding a *types.Definitions here would pin the runtime to the
	// tree that existed at build time.
	definitions *types.DefinitionStore
	teams       types.TeamRuntime
	sessions    storage.SessionWriter
	evidence    storage.EvidenceStore
	// limits is an explicit override layer (CLI flags such as --max-rounds),
	// never the snapshot itself: every turn reads defs.Limits from its own
	// snapshot and overlays the non-zero fields here, so a reload keeps the
	// command-line override in force.
	limits types.RuntimeLimits
	tasks  types.ToolTaskStore
	// taskControl stops a durable Tool task. The store can only record what a
	// task is doing; stopping it needs the executor that owns its context.
	// Optional, and nil-safe: without it Cancel reports what it could not stop
	// instead of pretending the work ended.
	taskControl types.ToolTaskCanceller
	media       types.MediaStore
	// transcripts is the per-Agent conversation store. A finished Team call
	// enters the caller's conversation through it as a tool result.
	transcripts types.AgentTranscriptStore
	// checkpoints holds unfinished agent turns. A recall deletes the ones its
	// turn left behind; optional, and a runtime without it simply leaves them.
	checkpoints types.AgentCheckpointStore
	// states closes the caller's todo items a finished Team call reports as
	// done. Optional, and nil-safe: without it the flow leaves caller State
	// alone.
	states *state.Store
	// resumeLocks serialises the resume entry points of one session. It is
	// keyed by session rather than held once for the runtime: a runtime serves
	// every conversation in the process, and one conversation's slow resume
	// must not delay another's.
	resumeLocks sync.Map

	// dispatchMu guards busyTeams, the in-process record of which Teams are
	// executing right now. A Team is a single execution unit, so two messages
	// for the same Team must not run at once: the scheduler marks a Team busy
	// before launching it and clears the mark when its round finishes. This is
	// the live counterpart of the persisted TeamSession.Status a scheduler
	// reads after a restart.
	dispatchMu sync.Mutex
	busyTeams  map[teamKey]bool
	// turnMu guards runningTurns: the sessions this process is executing a turn
	// for right now, keyed by the Team the turn started at. It is what tells
	// "the turn is still working" apart from "a crash left the session marked
	// running" — the event stream cannot, and getting it wrong means either
	// refusing a live turn or resuming a dead one. The empty key stands for a
	// turn whose starting Team is unknown; it counts as busy for every Team.
	turnMu       sync.Mutex
	runningTurns map[string]map[string]int
	// reservedTurns holds turns a drain has claimed and is about to start.
	// Without it the gap between claiming a queued message and the turn
	// marking itself live lets the next drain pick a second message for the
	// same Team.
	reservedTurns map[string]map[string]int
	// seqMu serializes isolated instance ordinal allocation. The ordinal is read
	// from the event stream and then incremented, so without it two dispatches
	// from one model response can pick the same number and collide.
	seqMu sync.Mutex
	// allocatedSeq remembers the highest isolated ordinal handed out per session
	// in this process, so an instance whose created-event has not been written
	// yet still reserves its number.
	allocatedSeq map[string]int
	// taskSlotMu guards taskSlotsPending: the per-session count of dispatches
	// that passed the active-instance ceiling check but whose created event is
	// not written yet. The check and the reservation are one locked step, so
	// active + pending never exceeds the ceiling.
	taskSlotMu       sync.Mutex
	taskSlotsPending map[string]int
	// turnCancels holds the cancel functions of the turns running in each
	// session, so Cancel can stop the work instead of only labelling the
	// session. A status written while the turn keeps going is a lie the user
	// sees as an answer arriving after they cancelled.
	turnCancels map[string]map[int]context.CancelFunc
	nextTurnID  int
	// steerMu guards steering: the inbox of user input that arrived while a
	// session's turn was running, keyed by session and starting Team. A message
	// here has already been stored in the mailbox; the inbox only decides
	// whether the running turn reads it now instead of after it ends.
	steerMu  sync.Mutex
	steering map[string]*steeringInbox
	// closedInterrupts records the sessions whose dangling executions have
	// already been given a terminal event by this process. One pass is enough:
	// the terminal it writes is what subsequent replays read.
	closedInterrupts map[string]bool
	// pendingResumeMu guards pendingResumes: the waiting Teams found in a
	// session's event log, cached at the lastSeq they were derived from so a
	// status read does not decode the large team_result snapshots again.
	pendingResumeMu sync.Mutex
	pendingResumes  map[string]pendingTeamResumeCacheEntry
	// pendingWakes de-duplicates wake retries for sessions that were still
	// running when their wake-up arrived.
	pendingWakes map[string]bool
	// derivedRecovery optionally answers a session's recovery flag from the
	// persisted session index, so a list request does not replay every log.
	derivedRecovery DerivedRecoverySource

	// wakeupMu guards wakeupIndex: the self-scheduled wake-ups this process
	// knows about, per session. The index is a cache over the event stream
	// (session.wakeup.created / fired / skipped / cancelled / expired), which stays
	// the source of truth so a restart rebuilds what is still due.
	wakeupMu    sync.Mutex
	wakeupIndex map[string]*wakeupIndex
	wakeupCfg   types.WakeupLimits
	// wakeupSignal nudges the scheduler loop to recompute its next deadline
	// after a registration or a cancellation. It is buffered and written
	// non-blocking: a nudge that arrives while one is already pending is the
	// same nudge.
	wakeupSignal chan struct{}
	// wakeupInflight marks the records the scheduler has started firing, so
	// the loop cannot start the same one twice before its state event lands.
	// Guarded by wakeupMu.
	wakeupInflight map[string]bool
	// wakeupHold pins a record until a retry is allowed, when the reschedule
	// itself could not be persisted. The loop takes the earliest scheduled
	// FireAt, so a record left at a FireAt it already passed is picked up
	// again immediately — without this the loop spins at full CPU whenever a
	// state event cannot be written. Guarded by wakeupMu.
	wakeupHold map[string]time.Time

	// cancelMu guards sessionWork: the cancel functions of background
	// executions this process is running for a session. A dispatched Team
	// outlives the turn that started it, so it cannot inherit that turn's
	// context — it was given context.Background() instead, which also meant
	// nothing could ever stop it. turnCancels covers the turn itself;
	// this covers the work the turn handed off before it ended.
	cancelMu    sync.Mutex
	sessionWork map[string]map[int]context.CancelFunc
	nextWorkID  int
	// wakeupSessionLister enumerates sessions for startup recovery. It is
	// injected because the sessions directory is app-layer layout.
	wakeupSessionLister func(context.Context) ([]string, error)
	// wakeupOnce starts the scheduler loop at most once. The loop is started on
	// demand rather than at build time: a process with no timers should not
	// hold a goroutine that does nothing, and a test that never schedules a
	// wake-up should not leave one behind.
	wakeupOnce sync.Once
	// lifecycle is the context the scheduler loop and the turns it fires run
	// under. Detached work still needs one cancellation path that is tied to
	// this runtime rather than to whichever request happened to build it:
	// without it the loop started with context.Background() had no way to stop
	// short of process exit. Stop cancels it.
	lifecycle     context.Context
	stopLifecycle context.CancelFunc
	// startedAt is when this process took over the workspace. Startup
	// reconciliation compares against it: anything updated before this moment was
	// left behind by whoever ran the workspace before us, however recently that
	// was.
	startedAt time.Time
	// wakeupSem bounds how many wake-up turns fire at once. The scheduler used
	// to launch one goroutine per due record, so a backlog of a thousand due
	// records became a thousand concurrent turns competing for the same store.
	// Records over the bound stay scheduled and are picked up by a later
	// iteration.
	wakeupSem     chan struct{}
	wakeupSemOnce sync.Once
	// wakeRetryInterval / wakeRetryAttempts override the wake-retry knobs.
	// Zero means "use the package default". They are per-runtime so the retry
	// goroutine never reads a value a test is rewriting.
	wakeRetryInterval time.Duration
	wakeRetryAttempts int

	// Cron scheduling state. cronRoot is the workspace root that holds
	// .agents/data/cron; the app layer injects it (see SetCronRoot). cronMu
	// serialises state.json writes from the leader's fire goroutines.
	cronRoot        string
	cronMu          sync.Mutex
	cronState       cronStateFile
	cronStateLoaded bool
	cronOnce        sync.Once
	cronSignal      chan struct{}
	// cronDone closes when the scheduling goroutine returns; Stop waits on it
	// so a stopped runtime leaves no writer behind for the workspace it used.
	cronDone chan struct{}

	// asyncDispatch opts the runtime into P0 mailbox dispatch: when the entry
	// team activates a team, the work is handed to a background goroutine and
	// the current FlowTurn ends immediately instead of waiting for the
	// activated team. It defaults to false, in which case
	// the activate path is byte-for-byte the synchronous behaviour it has
	// always had.
	asyncDispatch bool
	// wakeFn is the app-layer wake-up hook (usually go ResumeForMailbox).
	// It is called after a background dispatch finishes and the session is
	// idle enough to be resumed. nil means "no wake": the result message is
	// still recorded, the caller is expected to poll.
	wakeFn func(sessionID string)
	// eventDedupe records which (source, event_id) deliveries were already
	// consumed. The store is injected because the consumed log lives under
	// the workspace root, which this package does not know.
	eventDedupe EventDedupe
	// eventMu guards eventInflight: the events this process claimed and has
	// not finished accepting yet. A second delivery of the same event
	// arriving meanwhile is a duplicate rather than a second run.
	eventMu       sync.Mutex
	eventInflight map[string]bool
}

func NewRuntime(
	definitions *types.DefinitionStore,
	teamRuntime types.TeamRuntime,
	sessionWriter storage.SessionWriter,
	evidenceStore storage.EvidenceStore,
) *Runtime {
	lifecycle, stopLifecycle := context.WithCancel(context.Background())
	return &Runtime{
		definitions:    definitions,
		teams:          teamRuntime,
		sessions:       sessionWriter,
		evidence:       evidenceStore,
		limits:         types.RuntimeLimits{},
		busyTeams:      make(map[teamKey]bool),
		pendingWakes:   make(map[string]bool),
		wakeupIndex:    make(map[string]*wakeupIndex),
		wakeupCfg:      types.DefaultWakeupLimits(),
		wakeupSignal:   make(chan struct{}, 1),
		wakeupInflight: make(map[string]bool),
		lifecycle:      lifecycle,
		stopLifecycle:  stopLifecycle,
		startedAt:      time.Now().UTC(),
		wakeupSem:      make(chan struct{}, maxConcurrentWakeupFires),
	}
}

// Stop ends the background work this runtime started: the wake-up scheduler
// loop and any wake-up turn still firing.
//
// It deliberately does not cancel turns or Teams the caller already accepted —
// those have their own path (Cancel) and outliving a request is what makes
// "accept the message, answer later" work. Stop is about the runtime's own
// goroutines, which had no way to end before it existed.
func (r *Runtime) Stop() {
	if r == nil || r.stopLifecycle == nil {
		return
	}
	r.stopLifecycle()
	if r.cronDone != nil {
		<-r.cronDone
	}
}

// lifecycleContext is the context background work runs under. A runtime built
// as a zero value (tests do this) has no lifecycle, so it falls back to
// context.Background() and keeps the old behaviour.
func (r *Runtime) lifecycleContext() context.Context {
	if r != nil && r.lifecycle != nil {
		return r.lifecycle
	}
	return context.Background()
}

// wakeupSemaphore lazily builds the concurrency bound so a zero-value Runtime
// still gets one.
func (r *Runtime) wakeupSemaphore() chan struct{} {
	r.wakeupSemOnce.Do(func() {
		if r.wakeupSem == nil {
			r.wakeupSem = make(chan struct{}, maxConcurrentWakeupFires)
		}
	})
	return r.wakeupSem
}

// SetLimits records explicit limit overrides. Fields left zero keep reading
// from the definitions snapshot (defs.Limits), so a reload is not undone by
// the override and the override does not silently pin settings-owned fields.
func (r *Runtime) SetLimits(limits types.RuntimeLimits) {
	r.limits = limits
}

// effectiveLimits overlays the explicit overrides onto the snapshot limits and
// fills the defaults: the per-turn values every FlowTurn/TeamTurn reads.
func (r *Runtime) effectiveLimits(defs *types.Definitions) types.RuntimeLimits {
	limits := types.RuntimeLimits{}
	if defs != nil {
		limits = defs.Limits
	}
	overrides := r.limits
	if overrides.MaxTeamTurns > 0 {
		limits.MaxTeamTurns = overrides.MaxTeamTurns
	}
	if overrides.MaxCallsPerTeamTurn > 0 {
		limits.MaxCallsPerTeamTurn = overrides.MaxCallsPerTeamTurn
	}
	if overrides.MaxAgentRounds > 0 {
		limits.MaxAgentRounds = overrides.MaxAgentRounds
	}
	if overrides.MaxParallel > 0 {
		limits.MaxParallel = overrides.MaxParallel
	}
	if overrides.MaxActiveTeamSessions > 0 {
		limits.MaxActiveTeamSessions = overrides.MaxActiveTeamSessions
	}
	if overrides.TaskSessionOverflow != "" {
		limits.TaskSessionOverflow = overrides.TaskSessionOverflow
	}
	if overrides.TaskSessionOverflowTimeoutMs > 0 {
		limits.TaskSessionOverflowTimeoutMs = overrides.TaskSessionOverflowTimeoutMs
	}
	if overrides.MaxTaskContextDepth > 0 {
		limits.MaxTaskContextDepth = overrides.MaxTaskContextDepth
	}
	if overrides.MaxCoordinateRetries > 0 {
		limits.MaxCoordinateRetries = overrides.MaxCoordinateRetries
	}
	return limits.WithDefaults()
}

func (r *Runtime) SetTaskStore(tasks types.ToolTaskStore) {
	r.tasks = tasks
}

// SetCheckpointStore gives a recall a way to drop the checkpoints of the turn it
// takes back. A checkpoint holds that turn's messages; leaving it behind means a
// later resume can bring the recalled turn back to the model.
func (r *Runtime) SetCheckpointStore(checkpoints types.AgentCheckpointStore) {
	r.checkpoints = checkpoints
}

// SetTaskControl wires the cancel side of durable Tool tasks.
//
// The store alone cannot stop work: it records what a task is doing. A durable
// task runs on its own context, deliberately detached from the turn that
// created it, so cancelling a session reaches it through this handle or not at
// all. Optional: a runtime built without one still cancels turns and Teams,
// and cancelling a Task is refused rather than silently ignored.
func (r *Runtime) SetTaskControl(control types.ToolTaskCanceller) {
	r.taskControl = control
}

func (r *Runtime) SetMediaStore(store types.MediaStore) {
	r.media = store
}

// SetAsyncDispatch enables or disables asynchronous mailbox dispatch. When
// enabled, the entry team's activate hands the work to a background goroutine
// and the FlowTurn ends immediately; the activated team's result is posted
// back to the entry team's mailbox and the session is woken when idle. When
// disabled (the default) the activate path is fully synchronous and unchanged.
func (r *Runtime) SetAsyncDispatch(enabled bool) {
	r.asyncDispatch = enabled
}

// SetWaker injects the app-layer wake-up callback, usually
// `go ResumeForMailbox(sessionID)`. It may be nil; a nil waker means the
// background dispatch records the result but never wakes the session.
func (r *Runtime) SetWaker(fn func(sessionID string)) {
	r.wakeFn = fn
}

// SetEventDedupe wires the store that remembers which external events were
// already consumed. Without one, event delivery still runs but a redelivery
// cannot be recognised.
func (r *Runtime) SetEventDedupe(dedupe EventDedupe) {
	r.eventDedupe = dedupe
}

func (r *Runtime) persistContextBlocks(ctx context.Context, blocks []types.ContextBlock) ([]types.ContextBlock, error) {
	if len(blocks) == 0 || r.media == nil {
		return blocks, nil
	}
	result := make([]types.ContextBlock, len(blocks))
	for i, block := range blocks {
		result[i] = block
		if len(block.Parts) == 0 {
			continue
		}
		result[i].Parts = make([]types.ContentPart, len(block.Parts))
		for j, part := range block.Parts {
			result[i].Parts[j] = part
			if part.Media == nil {
				continue
			}
			stored, err := r.media.Store(ctx, *part.Media)
			if err != nil {
				return nil, err
			}
			result[i].Parts[j].Media = &stored
		}
	}
	return result, nil
}

func (r *Runtime) runningTeams(ctx context.Context, sessionID string) ([]string, error) {
	if r.sessions == nil {
		return nil, nil
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	live := r.liveIndexFor(sessionID)
	// Per instance, not per Team: one finished isolated instance must not make
	// a still-running sibling look finished (and the reverse).
	started := make(map[string]bool)
	finished := make(map[string]bool)
	teamOf := make(map[string]string)
	for _, event := range replay.Events {
		key := event.TeamSessionID
		if key == "" {
			key = "team:" + event.TeamID
		}
		switch event.Type {
		case types.EventTeamTurnStarted:
			started[key] = true
			teamOf[key] = event.TeamID
		case types.EventTeamTurnEnded:
			finished[key] = true
		}
	}
	seen := make(map[string]bool)
	running := make([]string, 0, len(started))
	for key := range started {
		if finished[key] {
			continue
		}
		liveNow := live.sessions[key]
		if strings.HasPrefix(key, "team:") {
			liveNow = live.teams[teamOf[key]]
		}
		if !liveNow {
			continue
		}
		team := teamOf[key]
		if team == "" || seen[team] {
			continue
		}
		seen[team] = true
		running = append(running, team)
	}
	sort.Strings(running)
	return running, nil
}

// sessionStatusOf returns the session's latest stored status, or empty when it
// cannot be read.
func (r *Runtime) sessionStatusOf(ctx context.Context, sessionID string) types.SessionStatus {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return ""
	}
	return session.Status
}

func (r *Runtime) loadSession(ctx context.Context, sessionID string) (types.FlowSession, error) {
	if r.sessions == nil {
		return types.FlowSession{}, errors.New("session writer is nil")
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.FlowSession{}, err
	}
	return flowSessionFromReplay(sessionID, replay)
}

// flowSessionFromReplay reads the session's current state out of its events:
// the last event carrying a session payload is the current one. The scan runs
// from the tail and decodes only that event, so a damaged older payload does
// not fail the load; it is split out so a caller that already holds the replay
// (the batch recovery fold) does not replay the session twice.
func flowSessionFromReplay(sessionID string, replay *storage.SessionReplay) (types.FlowSession, error) {
	if replay == nil {
		return types.FlowSession{}, fmt.Errorf("session %q has no session state", sessionID)
	}
	for index := len(replay.Events) - 1; index >= 0; index-- {
		event := replay.Events[index]
		if event.Payload == nil {
			continue
		}
		if _, ok := event.Payload["session"]; !ok {
			continue
		}
		var session types.FlowSession
		if err := decodePayloadValue(event, "session", &session); err != nil {
			return types.FlowSession{}, err
		}
		if session.ID == "" {
			return types.FlowSession{}, fmt.Errorf("session %q has no session state", sessionID)
		}
		return session, nil
	}
	return types.FlowSession{}, fmt.Errorf("session %q has no session state", sessionID)
}

func (r *Runtime) appendSessionEvent(ctx context.Context, sessionID string, event storage.SessionEvent) error {
	if r.sessions == nil {
		return errors.New("session writer is nil")
	}
	_, err := r.sessions.Append(ctx, sessionID, storage.LayerFlow, event)
	return err
}

func (r *Runtime) loadHistoricalFlowRecords(ctx context.Context, sessionID string) ([]types.SharedRecord, error) {
	if r.evidence == nil {
		return nil, nil
	}
	records, err := r.evidence.List(ctx, sessionID, types.RecordScopeFlow)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil || len(records) == 0 {
		return records, err
	}
	// A recalled turn's records are invalidated, not deleted: the history keeps
	// what the turn published, and the next turn must not read it back into
	// context. Filtering here rather than at each reader keeps the three call
	// sites of this function from drifting apart.
	invalid := make(map[string]bool)
	for _, record := range records {
		if record.Status == types.RecordInvalidated {
			invalid[record.RecordID] = true
		}
	}
	if len(invalid) == 0 {
		return records, nil
	}
	live := make([]types.SharedRecord, 0, len(records))
	for _, record := range records {
		if invalid[record.RecordID] {
			continue
		}
		live = append(live, record)
	}
	return live, nil
}

func (r *Runtime) appendTeamStartedEvents(
	ctx context.Context,
	sessionID string,
	flowTurn types.FlowTurn,
	teamSession types.TeamSession,
	teamTurn types.TeamTurn,
	team types.Team,
) error {
	if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionCreated,
			FlowSessionID: flowTurn.FlowSessionID,
			FlowTurnID:    flowTurn.ID,
			TeamSessionID: teamSession.ID,
			TeamTurnID:    teamTurn.ID,
		},
		Payload: map[string]any{"team_session": teamSession},
	}); err != nil {
		return err
	}
	return nil
}

// sessionStatusForTurn projects the terminal pair onto the session status a
// caller uses to decide whether the session accepts new input. "Waiting for
// someone" wins over "how it ended": a turn that is held open is not finished
// as far as the session is concerned.
func sessionStatusForTurn(reason types.TurnStopReason, awaiting types.TurnAwaiting) types.SessionStatus {
	switch awaiting {
	case types.AwaitingApproval:
		return types.SessionWaitingApproval
	case types.AwaitingTool:
		return types.SessionWaitingTool
	case types.AwaitingUser:
		return types.SessionIdle
	}
	switch reason {
	case types.StopCancelled:
		return types.SessionCancelled
	case types.StopEndTurn:
		return types.SessionCompleted
	case "":
		return types.SessionRunning
	default:
		return types.SessionFailed
	}
}

// terminalSessionStatus reports whether a TeamSession status means its round
// is over, as opposed to still running or parked waiting for someone.
func terminalSessionStatus(status types.SessionStatus) bool {
	switch status {
	case types.SessionCompleted, types.SessionFailed, types.SessionCancelled:
		return true
	}
	return false
}

// loaded" wants the answer for the definitions in force right now.
func (r *Runtime) validateDependencies(flowID string) error {
	defs := r.definitions.Snapshot()
	if defs == nil {
		return errors.New("definitions are nil")
	}
	if flowID != "" && flowID != defs.Flow.ID {
		return fmt.Errorf("flow %q is not loaded", flowID)
	}
	return defs.Flow.ValidateWithTeams(defs.Teams)
}

func dependenciesCompleted(dependencies []string, completed map[string]bool) bool {
	for _, dependency := range dependencies {
		if !completed[dependency] {
			return false
		}
	}
	return true
}

// fixedTargets returns the Teams a finished binding proceeds to, and whether
// the routing table named them explicitly. With explicit=false and no teams the
// caller falls back to the activating Team; explicit=true with no teams is a
// deliberate stop that wakes nobody.
//
// A binding may name a record instead of a list: the verdict that Call wrote
// then picks the destination, which is how a classification drives routing
// without any code knowing about it.
func fixedTargets(binding types.FlowTeamBinding, records []types.SharedRecord) ([]string, bool) {
	if binding.OnProceed == nil {
		return nil, false
	}
	return binding.OnProceed.ResolveTargets(records)
}

func teamInput(input string, spec types.InputSpec) string {
	if spec.UserMessage {
		return input
	}
	return ""
}

// recordTaskContextOf mirrors the rule used for call records: only isolated
// instances isolate their output; the coordination layer stays session-wide.
func recordTaskContextOf(session types.TeamSession) string {
	if session.IsIsolated() {
		return session.TaskContextID
	}
	return ""
}

// writeEvenIfCancelled returns a context still usable for writing when the
// caller's context has already been cancelled.
//
// Terminal events are the ledger: they are how the recovery check learns that a
// turn, team turn or call ended. Skipping them on cancellation makes an ordinary
// cancel indistinguishable from a crash, and the session then refuses new input
// until someone runs recovery.
func writeEvenIfCancelled(ctx context.Context) context.Context {
	if ctx == nil || ctx.Err() == nil {
		return ctx
	}
	return context.Background()
}

// ReconcileInterrupted writes an interrupted status for sessions whose previous
// process left an execution unfinished.
//
// The judgment itself is RecoveryStatus: it already knows how to tell a
// started-but-never-finished execution from a completed one. What was missing
// was anyone asking at startup — the calculation is per request, so a session
// nobody opened kept the "running" status its dead process wrote, and the page
// showed a turn that could never finish.
//
// Only terminal sessions are skipped outright. A session touched after this
// process started belongs to someone else — a second listener on another port is
// a normal way to try a build — so it is left alone. An earlier fixed grace
// period got the one case that matters wrong: the session the previous process
// was running when it died is updated seconds before the restart, and a window
// measured backwards from "now" never covered it.
func (r *Runtime) ReconcileInterrupted(ctx context.Context, sessionIDs []string) int {
	marked := 0
	cutoff := r.startedAt
	if cutoff.IsZero() {
		cutoff = time.Now().UTC()
	}
	for _, sessionID := range sessionIDs {
		if err := ctx.Err(); err != nil {
			return marked
		}
		session, err := r.loadSession(ctx, sessionID)
		if err != nil {
			continue
		}
		switch session.Status {
		case types.SessionCompleted, types.SessionFailed,
			types.SessionCancelled, types.SessionInterrupted:
			continue
		}
		if session.UpdatedAt.After(cutoff) {
			continue
		}
		status, err := r.RecoveryStatus(ctx, sessionID)
		if err != nil || len(status.Interrupted) == 0 {
			continue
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
			continue
		}
		marked += 1
	}
	return marked
}
