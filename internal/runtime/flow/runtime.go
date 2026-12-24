package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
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
	limits      types.RuntimeLimits
	tasks       types.ToolTaskStore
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
	// pendingWakes de-duplicates wake retries for sessions that were still
	// running when their wake-up arrived.
	pendingWakes map[string]bool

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
		limits:         types.RuntimeLimits{}.WithDefaults(),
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

func (r *Runtime) SetLimits(limits types.RuntimeLimits) {
	r.limits = limits.WithDefaults()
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
	interrupted := interruptedExecutions(replay.Events, r.liveIndexFor(sessionID))
	// A Team parked on a Tool whose task record is gone is not covered by the
	// check above: that check treats every waiting turn as resumable, which is
	// right until the thing it is waiting for no longer exists. Left out, such a
	// session has no path at all — Resume fails with "task not found",
	// HandleInput refuses a session waiting on a Tool, and Recover reports
	// nothing to recover.
	interrupted = append(interrupted, r.orphanedWaitingExecutions(ctx, replay.Events)...)
	sortInterrupted(interrupted)
	r.markResumableIsolatedTasks(ctx, sessionID, replay.Events, interrupted)
	/* A progress checkpoint is a resume point that re-runs nothing: the turn
	 * continues from where the tools left it. The replay policy that withdraws
	 * "safe to retry" guards a whole-turn retry, which is a different thing. */
	if progress, ok := pendingProgressResume(replay.Events); ok {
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
	history := recoveryHistory(replay.Events)
	if len(interrupted) > 0 &&
		session.Status != types.SessionCompleted &&
		session.Status != types.SessionFailed &&
		session.Status != types.SessionCancelled {
		session.Status = types.SessionInterrupted
	}
	return types.RecoveryStatus{
		Session:         session,
		Interrupted:     interrupted,
		RecoveryHistory: history,
	}, nil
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
		session.Status == types.SessionFailed ||
		session.Status == types.SessionCancelled {
		return nil
	}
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

// runTurnWithContext starts a turn under the definitions currently published.
// Every other turn entry point funnels through
// runTurnWithActivationsAndContext, which is where the snapshot is taken, so
// the tree is read exactly once per turn and every routing decision inside
// that turn comes from the same generation.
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
	// Publish that this process owns a live turn for the session, so a message
	// arriving mid-turn is queued rather than mistaken for a crash leftover.
	startingTeam := ""
	if len(initial) > 0 {
		startingTeam = initial[0].teamID
	}
	ctx, clearRunning := r.markTurnRunningFor(ctx, session.ID, startingTeam)
	defer clearRunning()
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
	recordFinalReply := func(reply string, fromEntry bool, teamID string) {
		if strings.TrimSpace(reply) != "" {
			result.FinalReply = reply
			result.FinalReplyFromEntry = fromEntry
			result.FinalReplyTeam = teamID
		}
	}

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

	for len(queue) > 0 {
		if err := contextErr(ctx); err != nil {
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, err)
		}

		ready, blocked := takeReadyActivations(queue, completedTeams, failedTeams, defs.Flow)
		ready, deferred := limitActivations(ready, r.limits.WithDefaults().MaxParallel)
		queue = append(deferred, blocked...)
		if len(ready) == 0 {
			// Activations whose dependencies failed are intentionally
			// discarded. Their work cannot be executed with valid inputs;
			// the Team that activated the failed one receives the original
			// TeamFailureReport instead. Do not turn this normal failure propagation into a
			// generic "activation graph cannot make progress" error.
			if len(queue) == 0 {
				break
			}
			progressErr := errors.New("flow activation graph cannot make progress")
			logging.Error("flow activation graph cannot make progress", map[string]any{
				"flow_session_id": session.ID,
				"flow_turn_id":    turn.ID,
				"error":           progressErr.Error(),
			})
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, progressErr)
		}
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
		if teamTurns+len(ready) > r.limits.MaxTeamTurns {
			limitErr := &limitError{
				Name:     "max_team_turns",
				Value:    r.limits.MaxTeamTurns,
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
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, limitErr)
		}
		teamTurns += len(ready)

		executions := make([]teamExecution, len(ready))
		var wg sync.WaitGroup
		var firstErr error
		var errMu sync.Mutex
		for i, current := range ready {
			wg.Add(1)
			go func(index int, current activation) {
				defer wg.Done()
				// One Team runs one round at a time across every turn of the
				// session: two parallel turns routed into the same Team must
				// queue for its execution slot instead of interleaving.
				acquireErr := r.acquireTeamSlot(ctx, session.ID, current.teamID, current.sessionSeq)
				if acquireErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = acquireErr
					}
					errMu.Unlock()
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
					allRecords,
					scopeSince,
					blocks,
				)
				executions[index] = execution
				if executionErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = executionErr
					}
					errMu.Unlock()
				}
			}(i, current)
		}
		wg.Wait()
		if firstErr != nil {
			logging.ErrorUnlessCancelled(firstErr, "team turn execution failed", map[string]any{
				"flow_session_id": session.ID,
				"flow_turn_id":    turn.ID,
			})
			return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, firstErr)
		}

		for _, execution := range executions {
			teamResult := execution.result
			result.TeamResults = append(result.TeamResults, teamResult)
			result.PendingToolTasks = append(result.PendingToolTasks, teamResult.PendingToolTasks...)
			result.PendingApprovals = append(result.PendingApprovals, teamResult.PendingApprovals...)
			result.Reply = joinReply(result.Reply, teamResult.Reply)
			allRecords = append(allRecords, teamResult.Records...)
			result.Records = append(result.Records, teamResult.Records...)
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
				result.Records = append(result.Records, *teamFailure)
				if err := r.publishFlowRecord(ctx, session, turn, *teamFailure); err != nil {
					return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, err)
				}
			}
			if summary := r.taskSummaryRecord(turn, execution); summary != nil {
				allRecords = append(allRecords, *summary)
				result.Records = append(result.Records, *summary)
				if err := r.publishFlowRecord(ctx, session, turn, *summary); err != nil {
					return r.finishTurn(ctx, withDeliveries(result, deliveries), types.SessionFailed, err)
				}
				r.notifyTaskSubscribers(ctx, session, turn, execution, *summary)
			}
		}

		// Resolve all routes after the batch has finished. A parallel batch
		// must not terminate on the first branch's wait decision and
		// accidentally discard sibling results.
		var routeFailure error
		var resolvedRoute *types.Route
		// Several sibling Teams can report to the same Team in one batch. A Team
		// that has an activator (or is the entry) is an aggregation point: it is
		// routed once per batch and sees every sibling's records, including
		// TeamFailureReport, instead of waking once per sibling.
		batchRoutes := make(map[string]struct{})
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
		enqueueBatchRoute := func(next activation) {
			key := next.teamID + "\x00" + next.callerTeam
			if _, aggregates := activators[next.teamID]; aggregates {
				key = next.teamID
			}
			if _, exists := batchRoutes[key]; exists {
				return
			}
			batchRoutes[key] = struct{}{}
			enqueue(next)
		}
		for _, execution := range executions {
			next := execution.next
			if next == nil {
				next = &types.Route{Action: types.NextProceed}
			}
			resolvedRoute = next
			if execution.result.Turn.Awaiting == types.AwaitingUser {
				// The Team paused mid-execution for user input. Do not route
				// it onward; the FlowTurn ends resumable instead.
				hasWaitInput = true
				recordFinalReply(execution.result.Reply, execution.activation.activator == "", execution.activation.teamID)
				continue
			}
			switch kind, known := classifyRoute(next.Action); {
			case !known:
				if routeFailure == nil {
					routeFailure = fmt.Errorf("unsupported next action %q", next.Action)
				}
			case kind == routeForward:
				targets := fixedTargets(execution.binding, execution.result.Records)
				if len(targets) == 0 {
					// With no fixed route the result goes back to whoever activated this Team.
					// The entry has no activator, so the FlowTurn ends and waits for the user.
					if execution.activation.activator == "" {
						hasWaitInput = true
						recordFinalReply(execution.result.Reply, execution.activation.activator == "", execution.activation.teamID)
						continue
					}
					targets = []string{execution.activation.activator}
				}
				for _, target := range targets {
					markDelivered(execution, target)
					enqueueBatchRoute(routeTo(target, execution.activation.teamID))
				}
			case kind == routeRetiredActivate:
				// Collaboration is an asynchronous tool now: a Team hands work to another
				// Team by calling the Team tool, which returns a task handle and delivers the
				// answer as a tool result.
				routeFailure = fmt.Errorf(
					"team %q asked to activate %v: routing dispatch is retired, call the Team tool instead",
					execution.activation.teamID, next.Teams)
				continue
			case kind == routeReturn:
				target := next.CallerTeam
				if target == "" {
					target = execution.activation.activator
				}
				if target == "" {
					hasWaitInput = true
					recordFinalReply(execution.result.Reply, execution.activation.activator == "", execution.activation.teamID)
					continue
				}
				markDelivered(execution, target)
				enqueueBatchRoute(routeTo(target, execution.activation.teamID))
			case kind == routeCoordinate:
				sourceTeam := execution.activation.teamID
				if coordinateRetries[sourceTeam] >= r.limits.MaxCoordinateRetries {
					routeFailure = fmt.Errorf(
						"team %q exceeded coordinate retry limit (%d): %s",
						sourceTeam,
						r.limits.MaxCoordinateRetries,
						next.Reason,
					)
					continue
				}
				coordinateRetries[sourceTeam]++
				// Hand the decision back to whoever activated this Team; with no activator
				// the user is the one to decide.
				if execution.activation.activator == "" {
					hasWaitInput = true
					recordFinalReply(execution.result.Reply, execution.activation.activator == "", execution.activation.teamID)
					continue
				}
				markDelivered(execution, execution.activation.activator)
				enqueueBatchRoute(routeTo(execution.activation.activator, execution.activation.teamID))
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
					recordFinalReply(execution.result.Reply, execution.activation.activator == "", execution.activation.teamID)
				}
			case kind == routeFail:
				if routeFailure == nil {
					routeFailure = errors.New(next.Reason)
				}
			}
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
		result.Turn.Next = resolvedRoute
		if len(queue) == 0 {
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
		}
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
		Limits:             r.limits,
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
func withDeliveries(result types.FlowTurnResult, deliveries []types.UserDelivery) types.FlowTurnResult {
	if len(deliveries) > 0 {
		result.Deliveries = deliveries
	}
	return result
}

// deliveryPayload renders deliveries as plain maps so the event survives a JSONL
// round-trip without changing shape for the caller.
func deliveryPayload(deliveries []types.UserDelivery) []map[string]any {
	if len(deliveries) == 0 {
		return nil
	}
	items := make([]map[string]any, 0, len(deliveries))
	for _, delivery := range deliveries {
		item := map[string]any{"text": delivery.Text}
		if delivery.TeamID != "" {
			item["team_id"] = delivery.TeamID
		}
		if delivery.MessageID != "" {
			item["message_id"] = delivery.MessageID
		}
		items = append(items, item)
	}
	return items
}

func (r *Runtime) finishTurn(
	ctx context.Context,
	result types.FlowTurnResult,
	status types.SessionStatus,
	runErr error,
) (types.FlowTurnResult, error) {
	// A cancelled turn reaches here through the very context Cancel cancelled.
	// The terminal event is the only record that the turn stopped, so it has to
	// be written on a context that is still alive.
	ctx = writeEvenIfCancelled(ctx)
	if logging.IsCancellation(runErr) {
		// Cancellation is not a failure of the work: it is the outcome the user
		// asked for, and reporting it as "failed" sends them looking for a bug.
		// The check is text-aware on purpose: a Team reports its reason as a
		// string, and a string cannot be unwrapped, so errors.Is alone let a
		// cancelled turn finish as failed.
		status = types.SessionCancelled
		runErr = errors.New("turn cancelled")
	}
	now := time.Now().UTC()
	currentStatus := r.sessionStatusOf(ctx, result.Session.ID)
	result.Session.Status = sessionStatusAfterTurn(status)
	// Another turn of this session may still be running: the session stays
	// running until the last one ends, or a client would read it as idle while
	// work is in flight. A waiting status is kept as-is: it names an action the
	// session still owes (an approval) and running would hide it.
	if result.Session.Status == types.SessionIdle && r.liveTurnCount(result.Session.ID) > 1 {
		result.Session.Status = types.SessionRunning
	}
	// Another turn may have parked on an approval while this one was finishing;
	// its state is not ours to clear.
	if result.Session.Status == types.SessionIdle && currentStatus == types.SessionWaitingApproval {
		result.Session.Status = types.SessionWaitingApproval
	}
	// A Team parked on a Tool task keeps the session in waiting_tool: the
	// completion callback only resumes a session in that state, so a parallel
	// turn ending must not clear it while the task is still out. Only an
	// existing waiting_tool is preserved: an ordinary turn that dispatched an
	// async Team (Team tool) must still end idle, or its result wake-up would
	// wait for an idle state the session never reaches.
	if result.Session.Status == types.SessionIdle &&
		currentStatus == types.SessionWaitingTool &&
		r.hasPendingToolTask(ctx, result.Session.ID) {
		result.Session.Status = types.SessionWaitingTool
	}
	result.Session.UpdatedAt = now
	/* The Team says who the turn is actually waiting for — AskUserQuestion sets
	 * user, a running Tool sets tool. turnEndpoint can only derive it from the
	 * session status, and every idle turn looks like "waiting for user" there,
	 * so its answer must not overwrite the specific one. */
	teamAwaiting := result.Turn.Awaiting
	stopReason, awaiting := turnEndpoint(status, runErr)
	result.Turn.StopReason = stopReason
	result.Turn.Awaiting = awaiting
	result.Turn.FinishedAt = &now
	if runErr != nil {
		result.Error = runErr.Error()
	}
	if status == types.SessionFailed {
		logging.ErrorUnlessCancelled(errors.New(result.Error), "flow turn failed", map[string]any{
			"flow_session_id": result.Session.ID,
			"flow_turn_id":    result.Turn.ID,
		})
	}

	// A caller relaying this turn needs the answer, not every intermediate
	// hop concatenated: FinalReply is the hop that ended the turn. Fall back
	// to the concatenation for turns that never reached that hop (a failure
	// before any route resolved).
	replyForCaller := result.Reply
	if strings.TrimSpace(result.FinalReply) != "" {
		replyForCaller = result.FinalReply
	}
	// Intermediate was decided when the turn started, from the activator of
	// its first hop. A mailbox turn may start with an activator and still end
	// at the entry Team — that final hop answers the user, so the turn is not
	// an intermediate step after all.
	if result.FinalReplyFromEntry {
		result.Turn.Intermediate = false
	}
	// A turn that ends while a Team it dispatched is still running is a progress
	// report, not an answer: the result coming back is where the user-visible
	// conclusion appears. Saying so keeps a client from presenting "已转给执行侧…"
	// as if it were the outcome — the shape that made multi-hop work look like
	// three repeated non-answers.
	if status == types.SessionIdle && r.hasPendingTeamCallFor(ctx, result.Session.ID, result.TeamResults) {
		result.Turn.Intermediate = true
	}
	// An intermediate turn has no answer, so it must not carry one in *any* shape.
	// Clearing only the event payload left the JSON-RPC response still holding
	// the progress line — that is the copy s20's client rendered as a message.
	if result.Turn.Intermediate {
		result.Reply = ""
		result.FinalReply = ""
		// Each Team's reply is a copy of the same progress line. Keeping them
		// "for diagnostics" is what let the text escape three times; the turn and
		// team records still carry it for anyone debugging from the event stream.
		for index := range result.TeamResults {
			result.TeamResults[index].Reply = ""
		}
		// A wake-up exists to tell the user what changed, so its text is a
		// delivery even when the turn is intermediate. Without this the one
		// message the feature is for is cleared by the rule above: the turn is
		// intermediate precisely because the downstream Team it is checking on
		// is still running.
		if result.Turn.Origin == turnOriginWakeup && strings.TrimSpace(replyForCaller) != "" {
			result.Deliveries = append(result.Deliveries, types.UserDelivery{
				MessageID: result.Turn.ID,
				TeamID:    result.FinalReplyTeam,
				Text:      truncateDelivery(replyForCaller, maxDeliveryChars),
			})
		}
	}
	// The turn's input snapshot is written once, with the started event. It is
	// the largest field a turn carries (the injected context blocks), and the
	// ended event is read for its terminal state, so repeating it here doubles
	// the size of the stream for a payload no reader combines with anything but
	// the start record.
	endedTurn := result.Turn
	endedTurn.ContextBlocks = nil
	payload := map[string]any{
		"session": result.Session,
		"turn":    endedTurn,
		"error":   result.Error,
		// reply and origin are hoisted to the top level because a caller
		// relaying the answer of an unattended turn reads them without
		// decoding the turn record.
		// A turn that stopped to ask has no answer: its reply is the Tool's own
		// confirmation, and publishing that reads as the assistant repeating a
		// system line. The question travels in pending_input instead.
		// Only a turn that stopped to ask drops its reply: there the text is the
		// Tool's own confirmation, and the question travels in pending_input. An
		// ordinary answer also ends "waiting for user", which is why this reads
		// the Team's signal rather than the derived status.
		"reply": replyPayloadField(replyForCaller,
			result.Turn.Intermediate || teamAwaiting == types.AwaitingUser),
		"origin": result.Turn.Origin,
		// origin says how the turn was woken (a mailbox message), not who
		// wrote the text. Consumers attributing a message to its producer
		// must read team.
		"team": result.FinalReplyTeam,
		// Contributors is the turn's provenance: which Team said what, and
		// which Team asked it. A reply written by the coordinating Team is a
		// restatement of other Teams' results; without this a consumer can
		// only see the writer and has to guess the source.
		"contributors": contributorPayload(result.TeamResults, result.Turn.Intermediate),
		"intermediate": result.Turn.Intermediate,
		// Deliveries travel with the turn event: they are results the user
		// must see as their own messages, independent of the reply above.
		"deliveries": deliveryPayload(result.Deliveries),
		// Two top-level fields so a reader never has to map an event name to a
		// status: stop_reason says how it ended, awaiting says who it waits for.
		"stop_reason": string(stopReason),
		"awaiting":    string(awaiting),
	}
	// A tripped backstop carries structured facts alongside its message, so a
	// reader can mark the turn, highlight the looping edges, or count how often
	// a limit fires without parsing the error string back into fields.
	var limit *limitError
	if errors.As(runErr, &limit) {
		payload["limit"] = limit.Payload()
	}
	if err := r.appendSessionEvent(ctx, result.Session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: result.Session.ID,
			FlowTurnID:    result.Turn.ID,
		},
		Payload: payload,
	}); err != nil {
		return result, err
	}
	/* A turn ending is a session state change, and it is recorded as one. Every
	 * other reader — the list, the record, a client asking "is this over" — reads
	 * session.updated; leaving the last of those at "running" is what made a
	 * finished turn look like it was still executing, and the field only got
	 * corrected at the next turn's start. */
	if err := r.appendSessionEvent(ctx, result.Session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionUpdated,
			FlowSessionID: result.Session.ID,
		},
		Payload: map[string]any{"session": result.Session},
	}); err != nil {
		return result, err
	}
	// Pairs with "flow turn started": the two lines let a reader follow any turn
	// from the process log alone, at the level a deployment actually runs.
	logging.Info("flow turn finished", map[string]any{
		"flow_session_id": result.Session.ID,
		"flow_turn_id":    result.Turn.ID,
		"stop_reason":     string(result.Turn.StopReason),
		"awaiting":        string(result.Turn.Awaiting),
		"team":            result.FinalReplyTeam,
		"intermediate":    result.Turn.Intermediate,
		"error":           result.Error,
		"duration_ms":     now.Sub(result.Turn.StartedAt).Milliseconds(),
	})
	// A message that arrived while this turn was running is waiting in the
	// mailbox. Start it now, in its own goroutine: this turn still holds the
	// caller's lock, and running it inline would either recurse or deadlock.
	go r.drainQueuedInput(context.Background(), result.Session.ID)
	return result, runErr
}

// contributorPayload lists what each Team in the turn said, in completion order.
// Replies are capped: this is provenance for display, not a transcript.
//
// CallerTeam is deliberately not included. It is whatever the Team wrote into
// its route as "return the result here", filled by the model and often naming
// the Team it just called — so it reads as both upstream and downstream
// depending on the turn. Exposing it as lineage would state a relationship the
// engine never recorded. The activation edge is engine-owned and belongs in
// TeamTurn if it is ever needed.
func contributorPayload(results []types.TeamTurnResult, intermediate bool) []map[string]any {
	// An intermediate turn has no answer to attribute. Its contributors carry the
	// same progress lines as its reply — s20's payload had reply="" and still
	// shipped "已转给执行侧…" here, which is all a client needs to render it.
	if intermediate {
		return nil
	}
	items := make([]map[string]any, 0, len(results))
	for _, result := range results {
		reply := strings.TrimSpace(result.Reply)
		if reply == "" {
			continue
		}
		items = append(items, map[string]any{
			"team":  result.Turn.TeamID,
			"reply": truncateRunes(reply, 300),
		})
	}
	return items
}

// truncateRunes caps text by rune count, marking the cut.
func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// runningTeams lists Teams of this session that are still executing in this
// process: started, never finished, and present in the runtime's busy set.
// A failed turn may have launched an async Team that keeps running after the
// turn itself failed. Starting a new turn then would stack a second turn on top
// of results still being produced, so continuation waits for them to drain —
// a transient condition, unlike the terminal session status this call no longer
// treats as blocking.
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
	var session types.FlowSession
	for _, event := range replay.Events {
		if event.Payload == nil {
			continue
		}
		if raw, ok := event.Payload["session"]; ok {
			if err := decodeValue(raw, &session); err != nil {
				return types.FlowSession{}, err
			}
		}
	}
	if session.ID == "" {
		return types.FlowSession{}, fmt.Errorf("session %q has no session state", sessionID)
	}
	return session, nil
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

// fixedTargets returns the Teams a finished binding proceeds to.
//
// A binding may name a record instead of a list: the verdict that Call wrote
// then picks the destination, which is how a classification drives routing
// without any code knowing about it. With neither, the caller falls back to the
// activating Team.
func fixedTargets(binding types.FlowTeamBinding, records []types.SharedRecord) []string {
	if binding.OnProceed == nil {
		return nil
	}
	return binding.OnProceed.ResolveFromRecords(records)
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

// selectFlowRecords keeps the session-wide contract: only records outside any
// sessionStatusAfterTurn maps a turn outcome onto the session state. A failed
// turn ends that turn, not the conversation: the session goes back to
// waiting_input so the next user message starts a new turn, while the turn
// itself keeps the failed status and the error callers display. SessionFailed
// stays in the enum for old session data; nothing new writes it.
// replyPayloadField is what a turn publishes as its text.
//
// A turn that is still waiting for a Team has no answer yet: its text is a
// progress line ("已转给执行侧…"). Publishing it invites every client to render
// it as the reply, and a client that does so twice — as s19 did — leaves the
// user with two identical progress lines and no conclusion. The intermediate
// flag alone is not enough: it only works if the client reads it.
//
// So an intermediate turn publishes no reply at all. The conclusion arrives on
// the turn that actually has one.
func replyPayloadField(reply string, intermediate bool) string {
	if intermediate {
		return ""
	}
	return reply
}

// HasPendingTeamWork reports whether a Team dispatched from this session is
// still running. Transports use it while following async turns: flow.jsonl
// records a dispatched Team only when it answers, so without this a follower
// sees an empty stream during the whole hand-over and closes early.
func (r *Runtime) HasPendingTeamWork(ctx context.Context, sessionID string) bool {
	return r.hasPendingTeamCall(ctx, sessionID)
}

// hasPendingTeamWork reports whether any pending Team task is still out.
// SessionBusy is the single answer for "is anything executing for this
// session": a live flow turn, a background Team round, detached session work,
// or a queued/running durable Tool task (an async TeamRun included). Status,
// recovery, record and the session list all read it instead of folding their
// own version from events.
func (r *Runtime) SessionBusy(ctx context.Context, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	if r.sessionTurnRunning(sessionID) {
		return true
	}
	if len(r.liveTeamsFor(sessionID)) > 0 {
		return true
	}
	if r.hasLiveSessionWork(sessionID) {
		return true
	}
	return r.hasPendingToolTask(ctx, sessionID)
}

// BusySessions answers SessionBusy for many sessions at once. The durable
// task store is read once for the whole set: SessionBusy reads it per call,
// which makes a list of N sessions cost N scans of the task directory.
func (r *Runtime) BusySessions(ctx context.Context, sessionIDs []string) map[string]bool {
	out := make(map[string]bool, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return out
	}
	pending := r.pendingToolTaskSessions(ctx)
	for _, sessionID := range sessionIDs {
		if sessionID == "" {
			continue
		}
		if r.sessionTurnRunning(sessionID) || len(r.liveTeamsFor(sessionID)) > 0 ||
			r.hasLiveSessionWork(sessionID) || pending[sessionID] {
			out[sessionID] = true
		}
	}
	return out
}

// pendingToolTaskSessions is the session set of every queued or running Tool
// task, read from the store once.
func (r *Runtime) pendingToolTaskSessions(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	if r.tasks == nil {
		return out
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return out
	}
	for _, task := range tasks {
		if task.FlowSessionID == "" {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			out[task.FlowSessionID] = true
		}
	}
	return out
}

func (r *Runtime) hasLiveSessionWork(sessionID string) bool {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	return len(r.sessionWork[sessionID]) > 0
}

// hasPendingTeamCall reports whether this session still has a Team call running.
// It is the only signal that tells "this turn answered the user" apart from
// "this turn handed work over and is waiting", and only the engine has it.
func (r *Runtime) hasPendingTeamCall(ctx context.Context, sessionID string) bool {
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
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			return true
		}
	}
	return false
}

// hasPendingToolTask reports whether any durable Tool task of this session is
// still out. A session with one is waiting_tool even when a parallel turn ends
// normally.
func (r *Runtime) hasPendingToolTask(ctx context.Context, sessionID string) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			return true
		}
	}
	return false
}

// hasPendingTeamCallFor is hasPendingTeamCall scoped to the Teams that ran in
// this turn. With several turns live in one session, another turn's Team call
// is not this turn's pending work, and reading it as such erased an answer
// that was already complete.
func (r *Runtime) hasPendingTeamCallFor(ctx context.Context, sessionID string, results []types.TeamTurnResult) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	teams := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Turn.TeamID != "" {
			teams[result.Turn.TeamID] = true
		}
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
		if len(teams) > 0 {
			if caller, _ := task.Arguments["caller_team"].(string); caller != "" && !teams[caller] {
				continue
			}
		}
		return true
	}
	return false
}

// markTurnRunning records that this process is executing a turn for a session.
// closeInterruptedTurns gives every execution left running a terminal event
// before this process starts a new turn on the session.
//
// A process that exits mid-turn leaves started events with no terminal: a
// replay of 128 real sessions found 13 such FlowTurns and 22 TeamTurns, all on
// the tail of a session. Without a terminal the state reads "still running"
// forever, so every consumer asking "is it done" has to infer it — and an
// inferred state is exactly what produces duplicated or missing output.
//
// Only the FlowTurn is closed here. Team and call turns belong to it: a client
// reading the flow level sees the session become resumable again, and the
// deeper records stay as they were for anyone debugging from the event stream.
func (r *Runtime) closeInterruptedTurns(ctx context.Context, sessionID string) {
	if r == nil || r.sessions == nil || sessionID == "" {
		return
	}
	r.turnMu.Lock()
	if r.closedInterrupts == nil {
		r.closedInterrupts = make(map[string]bool)
	}
	alreadyClosed := r.closedInterrupts[sessionID]
	r.closedInterrupts[sessionID] = true
	r.turnMu.Unlock()
	if alreadyClosed {
		return
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	for _, item := range interruptedExecutions(replay.Events, r.liveIndexFor(sessionID)) {
		if item.Kind != "flow_turn" || item.FlowTurnID == "" {
			continue
		}
		turn := types.FlowTurn{
			ID:            item.FlowTurnID,
			FlowSessionID: sessionID,
			Attempt:       item.Attempt,
			RecoveryOf:    item.RecoveryOf,
			Input:         item.Input,
			StopReason:    types.StopCancelled,
			StartedAt:     item.StartedAt,
			FinishedAt:    &now,
		}
		if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowTurnEnded,
				FlowSessionID: sessionID,
				FlowTurnID:    item.FlowTurnID,
				Attempt:       item.Attempt,
				RecoveryOf:    item.RecoveryOf,
			},
			Payload: map[string]any{
				"turn":  turn,
				"error": "interrupted: the process stopped while this turn was running",
				// intermediate keeps a truncated progress turn from being
				// relayed as an answer now that it has a terminal.
				"intermediate": true,
			},
		}); err != nil {
			logging.Warn("close interrupted turn failed", map[string]any{
				"flow_session_id": sessionID,
				"flow_turn_id":    item.FlowTurnID,
				"error":           err.Error(),
			})
		}
	}
}

// markTurnRunning publishes the turn as live and returns a context Cancel can
// cancel, plus the cleanup that unpublishes it.
//
// The empty Team is the "a turn is running but its starting Team is unknown"
// form: it keeps every Team busy, which is what callers that only know a turn
// is in flight need.
func (r *Runtime) markTurnRunning(ctx context.Context, sessionID string) (context.Context, func()) {
	return r.markTurnRunningFor(ctx, sessionID, "")
}

// markTurnRunningFor publishes a turn as live under the Team it started at.
// Two turns with different starting Teams may be live in one session at the
// same time; the same Team still runs one turn at a time.
func (r *Runtime) markTurnRunningFor(ctx context.Context, sessionID, teamID string) (context.Context, func()) {
	if sessionID == "" {
		return ctx, func() {}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	r.turnMu.Lock()
	if r.runningTurns == nil {
		r.runningTurns = make(map[string]map[string]int)
	}
	if r.runningTurns[sessionID] == nil {
		r.runningTurns[sessionID] = make(map[string]int)
	}
	if r.turnCancels == nil {
		r.turnCancels = make(map[string]map[int]context.CancelFunc)
	}
	if r.turnCancels[sessionID] == nil {
		r.turnCancels[sessionID] = make(map[int]context.CancelFunc)
	}
	r.runningTurns[sessionID][teamID]++
	r.nextTurnID++
	turnID := r.nextTurnID
	r.turnCancels[sessionID][turnID] = cancel
	r.turnMu.Unlock()
	// The inbox is published for exactly as long as this turn runs: a message
	// arriving inside that window is taken by the turn, and one arriving after
	// it falls back to the queue-and-drain path.
	clearInbox := r.registerSteeringInbox(sessionID, teamID)
	return turnCtx, func() {
		cancel()
		clearInbox()
		r.turnMu.Lock()
		if teams := r.runningTurns[sessionID]; teams != nil {
			teams[teamID]--
			if teams[teamID] <= 0 {
				delete(teams, teamID)
			}
			if len(teams) == 0 {
				delete(r.runningTurns, sessionID)
			}
		}
		if cancels := r.turnCancels[sessionID]; cancels != nil {
			delete(cancels, turnID)
			if len(cancels) == 0 {
				delete(r.turnCancels, sessionID)
			}
		}
		r.turnMu.Unlock()
	}
}

// sessionTurnRunning reports whether this process is running a turn for the
// session right now. Recovery reads it: "started, no completion" means
// interrupted only when nobody here is running it.
func (r *Runtime) sessionTurnRunning(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0
}

// cancelRunningTurn stops every turn this process is running for the session.
// Reporting "cancelled" without this leaves the in-flight model call and its
// answer to arrive afterwards.
func (r *Runtime) cancelRunningTurn(sessionID string) bool {
	r.turnMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.turnCancels[sessionID]))
	for _, cancel := range r.turnCancels[sessionID] {
		cancels = append(cancels, cancel)
	}
	r.turnMu.Unlock()
	if len(cancels) == 0 {
		return false
	}
	for _, cancel := range cancels {
		cancel()
	}
	return true
}

// isTurnRunning reports whether this process has a live turn for the session.
func (r *Runtime) isTurnRunning(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0
}

// anyTurnBusy reports whether this process has a live or claimed turn for the
// session, whatever Team it belongs to.
func (r *Runtime) anyTurnBusy(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0 || len(r.reservedTurns[sessionID]) > 0
}

// teamTurnRunning reports whether this process has a live turn for the session
// that owns teamID. A turn with an unknown starting Team counts for every Team.
func (r *Runtime) teamTurnRunning(sessionID, teamID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	teams := r.runningTurns[sessionID]
	if len(teams) == 0 {
		return false
	}
	if teams[""] > 0 {
		return true
	}
	return teams[teamID] > 0
}

// teamTurnBusy reports whether teamID in this session has a turn running or
// claimed and about to run. A queued message for the Team has to wait for it.
func (r *Runtime) teamTurnBusy(sessionID, teamID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if reserved := r.reservedTurns[sessionID]; len(reserved) > 0 {
		if reserved[""] > 0 || reserved[teamID] > 0 {
			return true
		}
	}
	teams := r.runningTurns[sessionID]
	if len(teams) == 0 {
		return false
	}
	if teams[""] > 0 {
		return true
	}
	return teams[teamID] > 0
}

// instanceTurnReservationKey names one isolated instance's reservation. The
// separator cannot appear in a binding name, so an instance reservation never
// collides with the Team-wide reservation a shared turn takes; the task_key is
// the identity, because a brand-new instance has no ordinal until it runs.
func instanceTurnReservationKey(teamID, taskKey string) string {
	return fmt.Sprintf("%s\x00%s", teamID, taskKey)
}

// reserveTeamTurn claims a Team's slot for a queued turn the drain is about to
// start, closing the window before the turn registers itself as live.
func (r *Runtime) reserveTeamTurn(sessionID, teamID string) {
	r.reserveTurn(sessionID, teamID)
}

// releaseTeamTurn releases the reservation taken by reserveTeamTurn.
func (r *Runtime) releaseTeamTurn(sessionID, teamID string) {
	r.releaseTurn(sessionID, teamID)
}

// reserveInstanceTurn is reserveTeamTurn for one isolated instance: the drain
// holds the slot the turn is about to take, and only the messages for that
// instance have to wait for it.
func (r *Runtime) reserveInstanceTurn(sessionID, teamID, taskKey string) {
	r.reserveTurn(sessionID, instanceTurnReservationKey(teamID, taskKey))
}

// releaseInstanceTurn releases the reservation taken by reserveInstanceTurn.
func (r *Runtime) releaseInstanceTurn(sessionID, teamID, taskKey string) {
	r.releaseTurn(sessionID, instanceTurnReservationKey(teamID, taskKey))
}

// instanceTurnReserved reports whether a drained turn was claimed for this
// instance and has not registered itself live yet.
func (r *Runtime) instanceTurnReserved(sessionID, teamID, taskKey string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return r.reservedTurns[sessionID][instanceTurnReservationKey(teamID, taskKey)] > 0
}

func (r *Runtime) reserveTurn(sessionID, key string) {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if r.reservedTurns == nil {
		r.reservedTurns = make(map[string]map[string]int)
	}
	if r.reservedTurns[sessionID] == nil {
		r.reservedTurns[sessionID] = make(map[string]int)
	}
	r.reservedTurns[sessionID][key]++
}

func (r *Runtime) releaseTurn(sessionID, key string) {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	slots := r.reservedTurns[sessionID]
	if slots == nil {
		return
	}
	slots[key]--
	if slots[key] <= 0 {
		delete(slots, key)
	}
	if len(slots) == 0 {
		delete(r.reservedTurns, sessionID)
	}
}

// liveTurnCount counts the live turns of one session, including the caller's
// own turn when finishTurn asks whether somebody else is still running.
func (r *Runtime) liveTurnCount(sessionID string) int {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	total := 0
	for _, count := range r.runningTurns[sessionID] {
		total += count
	}
	return total
}

// registerSessionWork returns a cancellable context for work that must outlive
// the turn that started it, plus a release func to call when that work ends.
//
// The context is deliberately not derived from the caller's: a dispatched Team
// keeps running after the FlowTurn returns, so inheriting that context would
// kill it at once. Detaching it from the caller does not mean detaching it from
// the session, which is what this map restores.
func (r *Runtime) registerSessionWork(sessionID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancelMu.Lock()
	if r.sessionWork == nil {
		r.sessionWork = make(map[string]map[int]context.CancelFunc)
	}
	if r.sessionWork[sessionID] == nil {
		r.sessionWork[sessionID] = make(map[int]context.CancelFunc)
	}
	id := r.nextWorkID
	r.nextWorkID++
	r.sessionWork[sessionID][id] = cancel
	r.cancelMu.Unlock()

	return ctx, func() {
		cancel()
		r.cancelMu.Lock()
		if work := r.sessionWork[sessionID]; work != nil {
			delete(work, id)
			if len(work) == 0 {
				delete(r.sessionWork, sessionID)
			}
		}
		r.cancelMu.Unlock()
	}
}

// cancelSessionWork stops every background execution registered for a session
// and reports how many were running. The cancel funcs are removed before being
// called so a concurrent release cannot double-delete.
func (r *Runtime) cancelSessionWork(sessionID string) int {
	r.cancelMu.Lock()
	work := r.sessionWork[sessionID]
	delete(r.sessionWork, sessionID)
	r.cancelMu.Unlock()

	for _, cancel := range work {
		cancel()
	}
	return len(work)
}

func sessionStatusAfterTurn(status types.SessionStatus) types.SessionStatus {
	if status == types.SessionFailed {
		return types.SessionIdle
	}
	return status
}

func joinReply(current, next string) string {
	if strings.TrimSpace(current) == "" {
		return next
	}
	if strings.TrimSpace(next) == "" {
		return current
	}
	return current + "\n\n" + next
}

func decodeValue(value any, target any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func newID(prefix string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return prefix + "_" + hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

// recentActivationWindow is how many activations a tripped Team-turn backstop
// reports. Six is enough to show a two-Team cycle repeating without turning
// the error into a log dump.
const recentActivationWindow = 6

// activationPair names one edge of the activation graph, e.g. "owner→worktree".
// The entry Team has no activator, so it is labelled distinctly rather than
// showing up as "→entry".
func activationPair(act activation) string {
	if act.activator == "" {
		return "entry→" + act.teamID
	}
	return act.activator + "→" + act.teamID
}

// topActivationPairs returns the most frequent edges, most-used first.
func topActivationPairs(counts map[string]int) []string {
	type pair struct {
		name string
		n    int
	}
	pairs := make([]pair, 0, len(counts))
	for name, n := range counts {
		pairs = append(pairs, pair{name, n})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].n != pairs[j].n {
			return pairs[i].n > pairs[j].n
		}
		return pairs[i].name < pairs[j].name
	})
	if len(pairs) > 3 {
		pairs = pairs[:3]
	}
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, fmt.Sprintf("%s ×%d", p.name, p.n))
	}
	return out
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

// selectFlowRecords keeps the session-wide contract: only records outside any
// task context are considered.
func selectFlowRecords(records []types.SharedRecord, spec types.InputSpec, since time.Time) []types.SharedRecord {
	return selectFlowRecordsInContext(records, spec, since, "", "", "")
}

// selectFlowRecordsInContext selects the records a call input names out of the
// session history.
func selectFlowRecordsInContext(records []types.SharedRecord, spec types.InputSpec, since time.Time, taskContextID, consumerTeam, flowTurnID string) []types.SharedRecord {
	return selectFlowRecordsInContextWithTask(records, spec, since, taskContextID, consumerTeam, flowTurnID, nil)
}

type sameTaskSessionsKey struct{}

// withSameTaskSessions carries the team sessions of the same business task
// (same task_key) into a dispatched Team's record selection. A blocked task
// continued by a new user message needs the upstream records produced before
// that message; those records belong to the same task chain.
func withSameTaskSessions(ctx context.Context, ids map[string]struct{}) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sameTaskSessionsKey{}, ids)
}

func sameTaskSessionsFromContext(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		return nil
	}
	ids, _ := ctx.Value(sameTaskSessionsKey{}).(map[string]struct{})
	return ids
}

// sameTaskRecord reports a flow-scope record produced by an instance of the
// same business task (same task_key).
func sameTaskRecord(record types.SharedRecord, sameTaskSessions map[string]struct{}) bool {
	if record.Scope != types.RecordScopeFlow || len(sameTaskSessions) == 0 {
		return false
	}
	_, ok := sameTaskSessions[record.Producer.TeamSessionID]
	return ok
}

func selectFlowRecordsInContextWithTask(records []types.SharedRecord, spec types.InputSpec, since time.Time, taskContextID, consumerTeam, flowTurnID string, sameTaskSessions map[string]struct{}) []types.SharedRecord {
	if spec.FlowRecords == nil && spec.Records == nil {
		return nil
	}

	allowed := make(map[string]struct{})
	for _, name := range spec.FlowRecords {
		allowed[name] = struct{}{}
	}
	for _, binding := range spec.Records {
		if binding.Record != "" {
			allowed[binding.Record] = struct{}{}
		}
	}

	// Evidence is append-only, so one record id appears once per revision.
	// Without folding to the latest revision, a record that has since been
	// settled reads as active again the moment its earlier copy is scanned.
	latest := make(map[string]int, len(records))
	for index, record := range records {
		latest[record.RecordID] = index
	}

	selected := make([]types.SharedRecord, 0, len(records))
	for index, record := range records {
		if latest[record.RecordID] != index {
			continue
		}
		if _, ok := allowed[record.Name]; !ok {
			continue
		}
		// Only an active record is input. A pending one is a progress line whose
		// work has not come back yet; superseded or invalidated text has already
		// been replaced or contradicted by what happened after it.
		if record.Status != "" && record.Status != types.RecordActive {
			continue
		}
		// A Team does not read its own words from an earlier turn as input. It
		// wrote them, and feeding a progress line back is how the entry Team
		// answered the user with its own sentence from five minutes earlier
		// (fs_xxx). Within one turn the record stays readable: that
		// is a Team continuing its own work, and examples/novel-rp relies on a
		// Team reading the record it produced (lobby declares ScenePlan as both
		// output and input).
		if consumerTeam != "" && record.Producer.TeamID == consumerTeam &&
			!sameTaskRecord(record, sameTaskSessions) &&
			flowTurnID != "" && record.Producer.FlowTurnID != flowTurnID {
			continue
		}
		// 记录跨轮留存：上一轮问题产生的结论不能被当成本轮已确认的事实。
		// 只取本轮会话窗口内的记录，避免 owner 把旧结论直接当答案（s13）。
		// 同一业务任务（同 task_key）的实例产出的 flow 记录例外：任务被
		// 阻塞后由新一轮用户消息续跑时，上游 Team 的产物早于本轮窗口，仍是
		// 本任务链的输入。
		if !sameTaskRecord(record, sameTaskSessions) &&
			!since.IsZero() && !record.CreatedAt.IsZero() && record.CreatedAt.Before(since) {
			continue
		}
		// Tasks are isolated by context: a record produced inside one task
		// context is invisible outside it. Records with no context belong to the
		// session-wide layer (coordination output) and stay visible to everyone,
		// which is what keeps a shared coordinator readable to its tasks.
		//
		// A flow-scope record is the exception: promoting an output to the flow
		// layer is how a team hands its result to the next one (a fix result to
		// the verification team), so it must not also be walled off by the
		// context of the task that produced it.
		if record.Scope != types.RecordScopeFlow &&
			record.Producer.TaskContextID != "" && record.Producer.TaskContextID != taskContextID {
			continue
		}
		selected = append(selected, record)
	}
	return selected
}

func selectFlowRecordsForBinding(records []types.SharedRecord, binding types.FlowTeamBinding, since time.Time, taskContextID, flowTurnID string, sameTaskSessions map[string]struct{}) []types.SharedRecord {
	return selectFlowRecordsInContextWithTask(records, binding.Inputs, since, taskContextID, binding.ID, flowTurnID, sameTaskSessions)
}

func recordIDs(records []types.SharedRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if record.RecordID != "" {
			ids = append(ids, record.RecordID)
		}
	}
	return ids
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
