package view

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/media"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type Handler struct {
	runtime  types.FlowRuntime
	sessions storage.SessionWriter
	tasks    types.ToolTaskStore
	cancel   types.ToolTaskCanceller
	// cleanSession removes derived per-session artifacts (transcripts,
	// checkpoints, tasks, temporary directory) when a session is archived.
	// Nil means the handler can only drop the temporary directory itself.
	cleanSession func(ctx context.Context, sessionID string) error
	// files is the read-only history source the web record view replays. It is
	// nil for handlers built without one; those answer 503 rather than panic.
	files storage.FileStore
	// workspace is the execution backend the preview panel reads through. Nil
	// for handlers built without one; those answer 503 rather than opening
	// files with their own path rules.
	workspace workspace.Workspace
	// build names the binary that is serving. Without it a deployment cannot be
	// identified from the outside: two restarts look identical, and a rollback
	// that silently kept the new binary looks like a rollback that worked.
	build BuildInfo
	// streamHeartbeat overrides the followed-stream heartbeat interval. Zero
	// means the package default; tests set a small value rather than waiting
	// fifteen seconds to observe one frame.
	streamHeartbeat time.Duration
	// serviceCtx ends long-lived responses when the process is going away.
	// http.Server.Shutdown waits for active handlers and a followed stream never
	// ends on its own, so without this every restart waits out the shutdown
	// deadline and the process is killed instead of drained.
	serviceCtx context.Context
	// records keeps the last replay of a session: a record request rebuilds the
	// same graph the previous one did while the event files stand still.
	records *recordCache
	// modelDefault/modelPool publish the model registry the process built.
	// They are only meaningful when hasModelPool is set; a handler built
	// without one has the config snapshot read models.json instead.
	modelDefault string
	modelPool    []string
	// modelProfiles is the registry behind modelPool: a name alone cannot
	// answer "what does this model do", which is what a reader asks next.
	modelProfiles map[string]types.ModelProfile
	// modelDiscovery is what each provider catalog returned before filtering.
	// The registry list cannot explain a model the provider offers and this
	// deployment does not run; the catalog can.
	modelDiscovery []types.DiscoverySnapshot
	// modelOrigins labels each profile as written, discovered, or both.
	modelOrigins map[string]string
	hasModelPool bool
	// definitions is the live definition store, so the configuration page
	// reports the Teams and Agents the runtime is serving rather than the tree
	// it started with. Nil means the handler has no definitions to report.
	definitions *types.DefinitionStore
	// writer applies edits back to definition files. Nil means the handler is
	// read-only, which is the case for handlers built without a config root.
	writer *definitions.Writer
	// knowledge runs incremental knowledge distillation and expiry archiving
	// for the /api/knowledge endpoints. Nil means those endpoints answer 503.
	knowledge *knowledge.DigestService
}

// SetKnowledgeDigest wires the knowledge digest service in. It is the same
// service the Knowledge tool calls, so the tool and the endpoints cannot
// disagree about checkpoints or archived entries.
func (h *Handler) SetKnowledgeDigest(service *knowledge.DigestService) {
	h.knowledge = service
}

// SetDefinitionWriter wires the writer that applies edits to definition files.
func (h *Handler) SetDefinitionWriter(writer *definitions.Writer) {
	h.writer = writer
}

// SetDefinitionStore wires the live store in. It is the same store the reload
// path publishes into, which is what keeps the page and the runtime from
// disagreeing after a definition is installed mid-run.
func (h *Handler) SetDefinitionStore(store *types.DefinitionStore) {
	h.definitions = store
}

// WithModelPool publishes the models the running process registered, so the
// config page lists what can actually be selected.
//
// It exists because models.json is not the whole registry any more: models
// discovered from a provider catalog live only in memory, and a page that
// re-read the file would show a list that silently omits them.
// SetModelOrigins publishes where each registered model came from.
func (h *Handler) SetModelOrigins(origins map[string]string) {
	h.modelOrigins = make(map[string]string, len(origins))
	for name, origin := range origins {
		h.modelOrigins[name] = origin
	}
}

// SetModelDiscovery publishes the catalog snapshots behind the registry.
func (h *Handler) SetModelDiscovery(snapshots []types.DiscoverySnapshot) {
	h.modelDiscovery = append([]types.DiscoverySnapshot{}, snapshots...)
}

func (h *Handler) WithModelPool(defaultModel string, available []string, profiles map[string]types.ModelProfile) *Handler {
	h.modelDefault = defaultModel
	h.modelPool = append([]string{}, available...)
	h.modelProfiles = make(map[string]types.ModelProfile, len(profiles))
	for name, profile := range profiles {
		h.modelProfiles[name] = profile
	}
	h.hasModelPool = true
	return h
}

// BuildInfo identifies a running binary.
type BuildInfo struct {
	Version string
	Commit  string
}

// SetBuildInfo lets the entrypoint publish what it was built from.
func (h *Handler) SetBuildInfo(info BuildInfo) {
	if h == nil {
		return
	}
	h.build = info
}

// SetServiceContext wires the process lifetime into the handlers that hold a
// connection open. Cancelling ctx ends those responses so a shutdown drains
// instead of waiting out its deadline.
func (h *Handler) SetServiceContext(ctx context.Context) {
	if h == nil {
		return
	}
	h.serviceCtx = ctx
}

func NewHandler() *Handler {
	return &Handler{runtime: &unconfiguredRuntime{}, records: newRecordCache()}
}

// processStartedAt is when this binary began serving. A turn whose last event is
// older than this cannot be executing here: the process that ran it is gone and
// its terminal event never arrived, so the session list reports it as at rest
// instead of "running" forever.
var processStartedAt = time.Now()

type unconfiguredRuntime struct{}

func (u *unconfiguredRuntime) Start(context.Context, types.StartFlowRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, fmt.Errorf("FlowRuntime is not configured")
}
func (u *unconfiguredRuntime) HandleInput(context.Context, string, string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, fmt.Errorf("FlowRuntime is not configured")
}
func (u *unconfiguredRuntime) Resume(context.Context, string, string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, fmt.Errorf("FlowRuntime is not configured")
}
func (u *unconfiguredRuntime) Cancel(context.Context, string) error {
	return fmt.Errorf("FlowRuntime is not configured")
}
func (u *unconfiguredRuntime) Status(context.Context, string) (types.FlowSession, error) {
	return types.FlowSession{}, fmt.Errorf("FlowRuntime is not configured")
}

func NewRuntimeHandler(runtime types.FlowRuntime) *Handler {
	return &Handler{runtime: runtime, records: newRecordCache()}
}

func NewRuntimeHandlerWithSessions(runtime types.FlowRuntime, sessions storage.SessionWriter) *Handler {
	return &Handler{runtime: runtime, sessions: sessions, records: newRecordCache()}
}

// NewRuntimeHandlerWithSessionsAndTasks wires the Flow APIs together with
// durable Tool task inspection/control. Task endpoints intentionally depend
// only on the public task interfaces, not on the Agent implementation.
// SetSessionCleaner wires the derived-artifact cleanup used when a session is
// archived. Optional: without it archiving still removes the temporary
// directory.
func (h *Handler) SetSessionCleaner(clean func(ctx context.Context, sessionID string) error) {
	h.cleanSession = clean
}

func NewRuntimeHandlerWithSessionsAndTasks(
	runtime types.FlowRuntime,
	sessions storage.SessionWriter,
	tasks types.ToolTaskStore,
	canceller types.ToolTaskCanceller,
) *Handler {
	return &Handler{
		runtime:  runtime,
		sessions: sessions,
		tasks:    tasks,
		cancel:   canceller,
		records:  newRecordCache(),
	}
}

type flowInputRequest struct {
	FlowID        string                  `json:"flow_id,omitempty"`
	FlowSessionID string                  `json:"flow_session_id,omitempty"`
	Input         string                  `json:"input,omitempty"`
	Message       string                  `json:"message,omitempty"`
	Content       json.RawMessage         `json:"content,omitempty"`
	Attachments   []types.MediaAttachment `json:"attachments,omitempty"`
	// Team names the Flow binding this turn should start at. Empty keeps the
	// entry Team, which is what every client did before targets existed.
	Team string `json:"team,omitempty"`
	// TaskKey names the isolated instance this message continues. Required for
	// an isolated target that is not starting a new instance.
	TaskKey string `json:"task_key,omitempty"`
	// NewInstance asks for a new isolated instance of Team.
	NewInstance bool `json:"new_instance,omitempty"`
	// Origin says how the turn was started: empty/"user" is a person, "event"
	// and "schedule" are external triggers. Any other value is refused.
	Origin string `json:"origin,omitempty"`
	// Trigger identifies the external event when Origin is "event".
	Trigger *types.TriggerInfo `json:"trigger,omitempty"`
	// Source labels where an empty session came from ("meta" for the one
	// conversation with meta). It is written into the session record, because
	// the page has to find that conversation again from any browser — a mark in
	// localStorage would only find it in the one that created it.
	Source string `json:"source,omitempty"`
}

// sessionSource narrows the source a client may write into a session record.
// The list renders it as a label and the page uses it to find the meta
// conversation, so an arbitrary string would put client text in both.
func sessionSource(value string) string {
	if strings.TrimSpace(value) == "meta" {
		return "meta"
	}
	return ""
}

type approvalRequest struct {
	types.HITLResponse
	ApprovalID string `json:"approval_id,omitempty"`
}

// HandleRun serves the /api/sessions path. The method decides what it means:
// GET reads the index, POST starts a new session. One path, because a page and
// a machine client should not need different bases for the same resource.
func (h *Handler) HandleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.HandleSessionList(w, r)
		return
	}
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}

	// UseNumber keeps an event payload's numbers as the literal the caller sent:
	// decoding them to float64 would print 1234567890 as 1.23456789e+09 in a
	// filter comparison or a dispatch value.
	var req flowInputRequest
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&req); err != nil {
		// An empty body asks for a blank session rather than reporting a bad
		// request: the "new session" button sends `{}`, and a client that opens
		// the conversation first sends nothing at all.
		if !errors.Is(err, io.EOF) {
			writeDecodeError(w, err)
			return
		}
	}
	if req.Input == "" {
		req.Input = req.Message
	}
	// Origin/trigger are checked before the empty-input shortcut: a bad origin
	// is the caller's mistake and must be reported even when the body carries
	// nothing else.
	origin, trigger, err := requestOrigin(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// An external event is a delivery, not a message: match it and claim its key
	// before any session exists, so an unmatched event (even one that carries no
	// input) does not open an empty session and lose its events.
	if isExternalOrigin(origin) {
		h.handleEventRun(w, r, req, origin, trigger)
		return
	}
	// Another turn on an existing session belongs to POST /api/sessions/{id}/turns.
	// A caller that still names a session here is told so rather than silently
	// handed a new one.
	if strings.TrimSpace(req.FlowSessionID) != "" ||
		strings.TrimSpace(r.URL.Query().Get("flow_session_id")) != "" ||
		strings.TrimSpace(r.URL.Query().Get("session_id")) != "" {
		http.Error(w, "to continue an existing session, POST /api/sessions/{id}/turns", http.StatusBadRequest)
		return
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// No session to continue and nothing to say yet: open an empty conversation.
	// The page navigates into it and the user types there, instead of waiting on
	// a form for a first turn that may take minutes to come back.
	// Input is compared without trimming on purpose: `{}` means "just open a
	// session", while `{"input":"   "}` is a caller that sent whitespace by
	// mistake and deserves the 400 below.
	if req.Input == "" && len(blocks) == 0 {
		if creator, ok := h.runtime.(types.SessionCreator); ok {
			var session types.FlowSession
			var createErr error
			if source := sessionSource(req.Source); source != "" {
				if withSource, ok := h.runtime.(types.SessionCreatorWithSource); ok {
					session, createErr = withSource.CreateSessionWithSource(r.Context(), req.FlowID, source, "")
				} else {
					session, createErr = creator.CreateSession(r.Context(), req.FlowID)
				}
			} else {
				session, createErr = creator.CreateSession(r.Context(), req.FlowID)
			}
			if createErr != nil {
				writeRuntimeError(w, about("flow", req.FlowID, createErr))
				return
			}
			writeJSON(w, types.FlowTurnResult{Session: session})
			return
		}
	}
	if strings.TrimSpace(req.Input) == "" {
		if len(blocks) == 0 {
			http.Error(w, "input, message, content, or attachments is required", http.StatusBadRequest)
			return
		}
		req.Input = contentBlockText(blocks)
	}
	var result types.FlowTurnResult
	in := types.UserInput{
		Text: req.Input, Blocks: blocks, Team: req.Team, TaskKey: req.TaskKey,
		NewInstance: req.NewInstance, Origin: origin, Trigger: trigger,
	}
	switch {
	case h.aimsAtTeam(in) || isExternalOrigin(in.Origin):
		// A targeted message needs a session to be aimed inside. Creating one
		// and then running the turn keeps the target meaningful; Start has no
		// way to express it.
		var session types.FlowSession
		if creator, ok := h.runtime.(types.SessionCreator); ok {
			session, err = creator.CreateSession(r.Context(), req.FlowID)
		} else {
			err = errTeamTargetUnsupported
		}
		if err == nil {
			result, err = h.runInput(r.Context(), session.ID, in)
		}
	default:
		result, err = h.runtime.Start(r.Context(), types.StartFlowRequest{
			FlowID: req.FlowID, Input: req.Input, ContextBlocks: blocks,
		})
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

// HandleTurns serves POST /api/sessions/{id}/turns: one turn of one session.
//
// By default it accepts the message and answers 202 without waiting for the
// turn; the turn's events arrive on the session stream. ?wait=1 runs the turn
// inside the request and answers with its result, for callers with no stream
// to read. The wait parameter only changes when the answer is sent, never
// whether the turn is accepted.
func (h *Handler) HandleTurns(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}
	wait := r.URL.Query().Get("wait") == "1"
	var req flowInputRequest
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.Input == "" {
		req.Input = req.Message
	}
	origin, trigger, err := requestOrigin(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var submitter types.AsyncFlowRuntime
	if !wait && !isExternalOrigin(origin) {
		var ok bool
		submitter, ok = h.runtime.(types.AsyncFlowRuntime)
		if !ok {
			http.Error(w, "runtime does not support asynchronous input", http.StatusNotImplemented)
			return
		}
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Input) == "" && len(blocks) == 0 {
		http.Error(w, "input, message, content, or attachments is required", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		req.Input = contentBlockText(blocks)
	}
	in := types.UserInput{
		Text: req.Input, Blocks: blocks, Team: req.Team, TaskKey: req.TaskKey,
		NewInstance: req.NewInstance, Origin: origin, Trigger: trigger,
	}
	if wait {
		result, err := h.runInput(r.Context(), sessionID, in)
		if err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		writeJSON(w, result)
		return
	}
	targeted, targetedOK := h.runtime.(types.TargetedFlowRuntime)
	var result types.FlowTurnResult
	if isExternalOrigin(in.Origin) {
		if events, ok := h.runtime.(types.EventFlowRuntime); ok {
			result, err = events.EnqueueEvent(r.Context(), sessionID, in, true)
		} else {
			err = errEventUnsupported
		}
	} else if targetedOK {
		result, err = targeted.SubmitUserInput(r.Context(), sessionID, in)
	} else if strings.TrimSpace(in.Team) != "" {
		err = errTeamTargetUnsupported
	} else {
		result, err = submitter.SubmitInput(r.Context(), sessionID, req.Input, blocks)
	}
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	// 202 states what happened: the message was taken. It does not promise the
	// turn will succeed — that, and the answer itself, arrive on the stream.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"session_id": result.Session.ID,
		"status":     "accepted",
		"queued":     result.Queued,
		// steered says the running turn already has the message; queued without
		// it means the next turn will. The distinction is the whole wait, so the
		// client needs both and the text to show with them.
		"steered":   result.Steered,
		"duplicate": result.Duplicate,
		"reply":     result.Reply,
	})
}

func (h *Handler) HandleStatus(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		session, err := h.runtime.Status(r.Context(), sessionID)
		if err != nil {
			writeReadError(w, about("session", sessionID, err), "session "+strconv.Quote(sessionID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(session)
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

// HandleTopology returns the Flow's configured Teams and their execution state
// in the session named by the path.
//
// It answers a different question from the event stream: the stream only knows
// what ran, so a status board built from it cannot show Teams that have not
// started. This endpoint carries the graph itself, which makes "nothing is
// running now" readable without losing the shape of the Flow.
func (h *Handler) HandleTopology(w http.ResponseWriter, r *http.Request) {
	runtime, ok := h.runtime.(types.TopologyRuntime)
	if !ok {
		http.Error(w, "topology is not supported by this runtime", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	topology, err := runtime.Topology(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("topology", sessionID, err), "flow topology")
		return
	}
	writeJSON(w, topology)
}

// HandleResult returns the durable current FlowSession state. It is a small
// polling endpoint used by machine transports after a waiting Tool/approval
// wake-up; the full turn result is returned by POST /api/sessions/{id}/turns or
// POST /api/sessions/{id}/approvals.
func (h *Handler) HandleResult(w http.ResponseWriter, r *http.Request) {
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	session, err := h.runtime.Status(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, types.FlowTurnResult{Session: session})
}

func (h *Handler) HandleStream(w http.ResponseWriter, r *http.Request) {
	if h.sessions == nil {
		http.Error(w, "SessionWriter is not configured", http.StatusServiceUnavailable)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.serviceCtx != nil {
		stopOnExit := context.AfterFunc(h.serviceCtx, cancel)
		defer stopOnExit()
	}
	lastID := int64(0)
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		_, _ = fmt.Sscanf(value, "%d", &lastID)
	}

	// follow keeps the stream open after a turn ends. A caller that wants to
	// see the turns this session starts on its own — a scheduled wake-up — has
	// no request in flight to subscribe with, so without this the stream would
	// close before the wake-up ever fired. Without the parameter the old
	// behaviour is unchanged: one turn's events, then close.
	follow := r.URL.Query().Get("follow") == "1"

	events, err := h.sessions.Subscribe(streamCtx, sessionID, lastID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "event stream for session "+strconv.Quote(sessionID))
		return
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// A followed stream never ends on a turn boundary, so it also has to keep
	// the connection warm: an idle connection is what an intermediary closes,
	// and the wake-up this mode exists to deliver arrives during that idle gap.
	if follow {
		interval := h.streamHeartbeat
		if interval <= 0 {
			interval = streamHeartbeatInterval
		}
		followStream(streamCtx, writer, events, interval)
		return
	}
	// Replaying a session that already ended has to deliver its *latest* turn,
	// not stop at the first terminal event in the file: a subscriber that sees
	// turn one only will re-render an old answer and never notice the turn it
	// actually asked about. The boundary below says where the recorded history
	// ends and whether that end is already settled.
	replayEnd, replaySettled := h.streamReplayBoundary(streamCtx, sessionID)
	for event := range events {
		if err := writer.WriteSessionEvent(event); err != nil {
			return
		}
		if event.Seq <= replayEnd {
			// Still replaying what was already recorded. Only the end of the
			// history can finish the response, and only when it is settled.
			if event.Seq == replayEnd && replaySettled {
				return
			}
			continue
		}
		if turnStreamEnded(event) {
			return
		}
	}
}

// streamReplayBoundary reports the last recorded sequence number and whether
// the session's newest event already closes the turn.
func (h *Handler) streamReplayBoundary(ctx context.Context, sessionID string) (int64, bool) {
	replay, err := h.sessions.Replay(ctx, sessionID)
	if err != nil || replay == nil || len(replay.Events) == 0 {
		return 0, false
	}
	return replay.LastSeq, turnStreamEnded(replay.Events[len(replay.Events)-1])
}

// turnStreamEnded reports whether this event is the last one a non-following
// subscriber needs.
//
// "Terminal" here means terminal for the turn, not for the session. An
// interactive turn ends waiting_input, so a subscriber that only stops on
// completed holds the connection open for ever: the client has to decide when
// to stop reading on its own, and every ordinary question leaks a connection
// until something upstream times it out.
//
// An intermediate turn is the exception. It also ends waiting_input, but it is a
// progress report and the conclusion it reports on has not been produced yet;
// closing there hands the client the handoff and drops the answer.
func turnStreamEnded(event storage.SessionEvent) bool {
	if event.Type != types.EventFlowTurnEnded {
		return false
	}
	awaiting, _ := event.Payload["awaiting"].(string)
	if awaiting == string(types.AwaitingUser) {
		// Waiting for the user ends the stream unless the turn is only a
		// progress report: then the answer is still coming from downstream.
		intermediate, _ := event.Payload["intermediate"].(bool)
		return !intermediate
	}
	return true
}

// streamHeartbeatInterval bounds how long a followed stream stays silent.
//
// A followed stream can legitimately idle for minutes between turns, and an
// intermediary that treats an idle connection as dead will close it. A comment
// frame is the only SSE frame clients are required to ignore, so it keeps the
// connection warm without adding an event type every consumer must filter.
const streamHeartbeatInterval = 15 * time.Second

// followStream serves a stream that outlives the current turn.
func followStream(ctx context.Context, writer *SSEWriter, events <-chan storage.SessionEvent, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := writer.WriteComment("ping"); err != nil {
				return
			}
		case event, ok := <-events:
			if !ok {
				return
			}
			if err := writer.WriteSessionEvent(event); err != nil {
				return
			}
		}
	}
}

// wakeupStatsProvider is implemented by a runtime that owns scheduled
// wake-ups. It is an optional interface so the handler keeps working with any
// FlowRuntime, including the fakes used in tests.
type wakeupStatsProvider interface {
	WakeupStats(ctx context.Context) (pending int, sessions int)
}

// healthResponse is what an embedding client probes before it starts sending
// work: a process that is up but has no runtime is not ready.
type healthResponse struct {
	Ready          bool   `json:"ready"`
	Version        string `json:"version"`
	Commit         string `json:"commit"`
	PendingWakeups int    `json:"pending_wakeups"`
	SessionsLoaded int    `json:"sessions_loaded"`
}

// HandleHealth reports readiness and how many wake-ups are waiting. The counts
// are what an operator needs to answer "did the engine remember my timers
// across the restart" without reading the event logs.
func (h *Handler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	response := healthResponse{
		Ready:   h.runtime != nil,
		Version: h.build.Version,
		Commit:  h.build.Commit,
	}
	if provider, ok := h.runtime.(wakeupStatsProvider); ok {
		response.PendingWakeups, response.SessionsLoaded = provider.WakeupStats(r.Context())
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (h *Handler) HandleRecoveryStatus(w http.ResponseWriter, r *http.Request) {
	recovery, ok := h.runtime.(types.RecoveryRuntime)
	if !ok {
		http.Error(w, "RecoveryRuntime is not configured", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	status, err := recovery.RecoveryStatus(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "recovery status for session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, status)
}

// HandleTaskTree serves GET /api/sessions/{id}/tasks: the derived task forest
// of one session (isolated task nodes, parent/children, awaiting state).
func (h *Handler) HandleTaskTree(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("view") == "sidebar" {
		h.writeSidebarTasks(w, r, sessionID)
		return
	}
	tasks, ok := h.runtime.(types.TaskTreeRuntime)
	if !ok {
		http.Error(w, "TaskTreeRuntime is not configured", http.StatusNotImplemented)
		return
	}
	tree, err := tasks.TaskTree(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "task tree for session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, tree)
}

func (h *Handler) HandleRecover(w http.ResponseWriter, r *http.Request) {
	recovery, ok := h.runtime.(types.RecoveryRuntime)
	if !ok {
		http.Error(w, "RecoveryRuntime is not configured", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	var req types.RecoveryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	result, err := recovery.Recover(r.Context(), sessionID, req)
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	writeJSON(w, result)
}

func (h *Handler) HandleResume(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		var req flowInputRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeDecodeError(w, err)
			return
		}
		if req.Input == "" {
			req.Input = req.Message
		}
		blocks, err := requestContextBlocks(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.Input) == "" {
			req.Input = contentBlockText(blocks)
		}
		var result types.FlowTurnResult
		if rich, ok := h.runtime.(types.RichFlowRuntime); ok {
			result, err = rich.ResumeWithContext(r.Context(), sessionID, req.Input, blocks)
		} else {
			result, err = h.runtime.Resume(r.Context(), sessionID, req.Input)
		}
		if err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

// HandleApproval resumes a durable Agent Tool approval. The optional
// interface keeps existing FlowRuntime implementations source-compatible.
func (h *Handler) HandleApproval(w http.ResponseWriter, r *http.Request) {
	runtime, ok := h.runtime.(types.ApprovalFlowRuntime)
	if !ok {
		http.Error(w, "approval resume is not configured", http.StatusNotImplemented)
		return
	}
	var req approvalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// The session comes from the path: the decision belongs to exactly one
	// session, and naming it here is what keeps an approval from landing on
	// whichever session the caller happened to hold.
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	requestID := req.RequestID
	if requestID == "" {
		requestID = req.ApprovalID
	}
	if strings.TrimSpace(requestID) == "" {
		http.Error(w, "approval_id is required", http.StatusBadRequest)
		return
	}
	req.RequestID = requestID
	if req.DecidedAt.IsZero() {
		req.DecidedAt = time.Now().UTC()
	}
	if req.Channel == "" {
		req.Channel = "http"
	}

	resume := func(ctx context.Context) (types.FlowTurnResult, error) {
		if auditable, ok := h.runtime.(types.AuditableApprovalFlowRuntime); ok {
			return auditable.ResumeApprovalWithResponse(ctx, sessionID, req.HITLResponse)
		}
		return runtime.ResumeApproval(ctx, sessionID, req.RequestID, req.Approved, req.Reason)
	}

	// A decision is an instruction, not a result: the turn it resumes can run for
	// minutes. Holding the request open for it is why the page said "approved"
	// only once the work was done, and why the request lasted as long as the turn
	// did. The web channel acknowledges at once and follows the turn on the event
	// stream it is already subscribed to; other callers keep the synchronous
	// answer they were written against.
	if req.Channel == "web" {
		go func() {
			if _, err := resume(context.Background()); err != nil {
				logging.Error("resume after approval", map[string]any{
					"flow_session_id": sessionID,
					"error":           err.Error(),
				})
			}
		}()
		writeJSON(w, map[string]any{"accepted": true, "session_id": sessionID})
		return
	}

	result, err := resume(r.Context())
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	writeJSON(w, result)
}

// aimsAtTeam reports whether this message addresses a Team, either explicitly or
// in its text. The text half is why a first message can be aimed at all: Start
// has no target parameter, so the point where the session is created is also the
// only point where the two forms have to agree.
func (h *Handler) aimsAtTeam(in types.UserInput) bool {
	if strings.TrimSpace(in.Team) != "" {
		return true
	}
	_, _, ok := flowtarget.Cut(in.Text)
	return ok
}

// errTeamTargetUnsupported is returned when a client names a Team but the
// runtime in this build cannot start a turn there. Silently ignoring the field
// would answer with the entry Team and leave "@name" in the prompt.
var errTeamTargetUnsupported = errors.New("runtime does not support starting a turn at a named team")

// errEventUnsupported is returned when a client sends an external event but the
// runtime in this build cannot take one. Dropping the origin would run the event
// as if a person had asked.
var errEventUnsupported = errors.New("runtime does not support external events")

// isExternalOrigin reports whether an input asks for an external trigger.
func isExternalOrigin(origin string) bool {
	return origin == "event" || origin == "schedule"
}

// requestOrigin validates the origin/trigger pair a request carried. An unknown
// origin is a 400 rather than a fallback to "user": defaulting would silently
// lose who started the turn.
func requestOrigin(req flowInputRequest) (string, *types.TriggerInfo, error) {
	origin := strings.TrimSpace(req.Origin)
	if err := types.ValidateTrigger(origin, req.Trigger); err != nil {
		return "", nil, err
	}
	if err := types.ValidateEventTargeting(origin, req.Team, req.TaskKey, req.NewInstance); err != nil {
		return "", nil, err
	}
	return origin, req.Trigger, nil
}

// handleEventRun serves POST /api/sessions for an external event delivery. The
// session it needs is created only once the event is known to be matched and
// not already consumed; an unmatched or duplicate delivery answers with a
// FlowTurnResult whose session is empty and opens nothing.
func (h *Handler) handleEventRun(w http.ResponseWriter, r *http.Request, req flowInputRequest, origin string, trigger *types.TriggerInfo) {
	if strings.TrimSpace(req.FlowSessionID) != "" ||
		strings.TrimSpace(r.URL.Query().Get("flow_session_id")) != "" ||
		strings.TrimSpace(r.URL.Query().Get("session_id")) != "" {
		http.Error(w, "to continue an existing session, POST /api/sessions/{id}/turns", http.StatusBadRequest)
		return
	}
	if dedupe, ok := h.runtime.(types.EventDedupeRuntime); ok && trigger != nil {
		if seen, seenErr := dedupe.EventConsumed(r.Context(), trigger.Source, trigger.EventID); seenErr == nil && seen {
			writeJSON(w, types.FlowTurnResult{Duplicate: true})
			return
		}
	}
	if match, ok := h.runtime.(types.EventMatchRuntime); ok && trigger != nil {
		fire, matchErr := match.EventWouldFire(r.Context(), trigger)
		if matchErr == nil && !fire {
			writeJSON(w, types.FlowTurnResult{})
			return
		}
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	creator, ok := h.runtime.(types.SessionCreator)
	if !ok {
		http.Error(w, errTeamTargetUnsupported.Error(), http.StatusBadRequest)
		return
	}
	session, err := creator.CreateSession(r.Context(), req.FlowID)
	if err != nil {
		writeRuntimeError(w, about("flow", req.FlowID, err))
		return
	}
	text := req.Input
	if strings.TrimSpace(text) == "" && len(blocks) > 0 {
		text = contentBlockText(blocks)
	}
	result, err := h.runInput(r.Context(), session.ID, types.UserInput{
		Text: text, Blocks: blocks, Origin: origin, Trigger: trigger,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, result)
}

// runInput sends one message to the runtime, preferring the targeted entry
// point. Every HTTP input path goes through here so the three of them cannot
// disagree about what a team field means.
func (h *Handler) runInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	if isExternalOrigin(in.Origin) {
		if events, ok := h.runtime.(types.EventFlowRuntime); ok {
			return events.EnqueueEvent(ctx, sessionID, in, false)
		}
		return types.FlowTurnResult{}, errEventUnsupported
	}
	if targeted, ok := h.runtime.(types.TargetedFlowRuntime); ok {
		return targeted.HandleUserInput(ctx, sessionID, in)
	}
	if strings.TrimSpace(in.Team) != "" {
		return types.FlowTurnResult{}, errTeamTargetUnsupported
	}
	if rich, ok := h.runtime.(types.RichFlowRuntime); ok {
		return rich.HandleInputWithContext(ctx, sessionID, in.Text, in.Blocks)
	}
	return h.runtime.HandleInput(ctx, sessionID, in.Text)
}

// feedback state lives with the handler: one report per window, and the rest of
// the window is answered with the issue that already exists.
func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// writeRuntimeError maps a runtime failure to the status code a client acts on.
// The distinction that matters is "the thing you named does not exist" versus
// "the request you sent is wrong": a 400 on an expired session teaches the
// client to fix its request, so it retries a session that is gone instead of
// starting a new one.
func writeRuntimeError(w http.ResponseWriter, err error) {
	if isNotFound(err) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	/* A state refusal is not a request-shape error: there is no field the
	 * caller can repair, it has to recover or undo an earlier turn first.
	 * Answering 400 made every such refusal indistinguishable from a typo,
	 * and the browser had nothing to show but the number. */
	if errors.Is(err, types.ErrReplayBlocked) || errors.Is(err, types.ErrUnfinishedExecution) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// writeReadError answers a failed read.
//
// A read names its subject and asks for it; there is no request shape the caller
// can repair. So "not found" is the one answer it can act on and everything else
// is ours: reporting an unreadable state file as 404 tells the client the session
// is gone, and it drops work that a retry would have found. The 5xx body carries
// the reason so an operator can act on it, but never a stack.
func writeReadError(w http.ResponseWriter, err error, subject string) {
	if isNotFound(err) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.Error(w, "internal error reading "+subject+": "+err.Error(), http.StatusInternalServerError)
}

// writeDecodeError answers a body that could not be read as JSON.
//
// Almost every decode failure is the request's fault. The exception is the
// server's own cap: a body over the limit arrives here as *http.MaxBytesError,
// and answering 400 would tell the client its JSON was malformed when the real
// answer is "send less".
func writeDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, fmt.Sprintf("request body exceeds the %d byte limit", tooLarge.Limit), http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// resourceError names what a failure was about.
//
// "file not found" alone leaves a client with several ids in flight unable to
// tell which one to drop, and leaves a human reading the body unable to tell
// what the engine looked for. The id is quoted because it comes from the
// request: quoting escapes anything that would otherwise corrupt the body.
type resourceError struct {
	resource string
	id       string
	err      error
}

func (e *resourceError) Error() string {
	return e.resource + " " + strconv.Quote(e.id) + ": " + e.err.Error()
}

func (e *resourceError) Unwrap() error { return e.err }

// about names the resource a failure belongs to. A failure that already names
// one is left alone: wrapping it twice would print the id twice.
func about(resource, id string, err error) error {
	if err == nil {
		return nil
	}
	var named *resourceError
	if errors.As(err, &named) {
		return err
	}
	return &resourceError{resource: resource, id: id, err: err}
}

// isNotFound reports whether the failure means "no such session/task/approval".
// Storage reports it as storage.ErrNotFound; a few call sites wrap the
// workspace's own sentinel instead.
func isNotFound(err error) bool {
	return errors.Is(err, storage.ErrNotFound) ||
		errors.Is(err, workspace.ErrFileNotFound) ||
		errors.Is(err, agent.ErrToolTaskNotFound)
}

func requestContextBlocks(req flowInputRequest) ([]types.ContextBlock, error) {
	var text string
	var parts []types.ContentPart
	if len(req.Content) > 0 {
		parsedText, parsedParts, err := media.ParseMessageContent(req.Content)
		if err != nil {
			return nil, err
		}
		text = parsedText
		parts = append(parts, parsedParts...)
	}
	if len(req.Attachments) > 0 {
		for _, attachment := range req.Attachments {
			if strings.TrimSpace(attachment.SourceType) == "" {
				if attachment.DataBase64 != "" {
					attachment.SourceType = "base64"
				} else if attachment.Path != "" {
					attachment.SourceType = "path"
				} else if attachment.URL != "" {
					attachment.SourceType = "url"
				}
			}
			kind := attachment.Kind
			if kind == "" {
				kind = "file"
			}
			parts = append(parts, types.ContentPart{Type: kind, Media: &attachment})
		}
	}
	if strings.TrimSpace(text) == "" && len(parts) == 0 {
		return nil, nil
	}
	// The agent reads its input text from this block, not from the `input` field
	// beside it. A request that carries only attachments has no text of its own,
	// so without this the words that came with the picture are dropped and the
	// turn runs on an empty message.
	if strings.TrimSpace(text) == "" {
		text = strings.TrimSpace(req.Input)
		if text == "" {
			text = strings.TrimSpace(req.Message)
		}
	}
	return []types.ContextBlock{{
		Kind: "input", Text: text, Parts: parts, Source: "http",
		Stability: "dynamic", Priority: 80, Compressible: true,
	}}, nil
}

func contentBlockText(blocks []types.ContextBlock) string {
	var parts []string
	for _, block := range blocks {
		if strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (h *Handler) HandleCancel(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		if err := h.runtime.Cancel(r.Context(), sessionID); err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":     "cancelled",
			"session_id": sessionID,
		})
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

func taskIDFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.PathValue("task_id"))
}

// HandleTaskStatus returns the durable state of one asynchronous Tool task.
func (h *Handler) HandleTaskStatus(w http.ResponseWriter, r *http.Request) {
	if h.tasks == nil {
		http.Error(w, "ToolTaskStore is not configured", http.StatusServiceUnavailable)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	task, err := h.tasks.Load(r.Context(), taskID)
	if err != nil {
		writeReadError(w, about("task", taskID, err), "task "+strconv.Quote(taskID))
		return
	}
	writeJSON(w, task)
}

// HandleTaskCancel requests cancellation and is idempotent for terminal
// tasks. The task runner owns the actual context cancellation.
func (h *Handler) HandleTaskCancel(w http.ResponseWriter, r *http.Request) {
	if h.cancel == nil {
		http.Error(w, "ToolTaskCanceller is not configured", http.StatusServiceUnavailable)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	if err := h.cancel.Cancel(r.Context(), taskID); err != nil {
		// Cancelling a task nobody dispatched is the same class of answer as
		// asking for a session that does not exist: the id is unknown, not the
		// request malformed. A client that sees 400 here fixes its request; a 404
		// tells it the work is already gone.
		writeRuntimeError(w, about("task", taskID, err))
		return
	}
	status := types.ToolTaskStatus(types.ToolTaskCancelled)
	if h.tasks != nil {
		if task, err := h.tasks.Load(r.Context(), taskID); err == nil {
			status = task.Status
		}
	}
	writeJSON(w, map[string]any{
		"task_id": taskID,
		"status":  status,
	})
}

// HandleTaskStream publishes the current task and subsequent durable
// progress/final-state updates as Server-Sent Events.
func (h *Handler) HandleTaskStream(w http.ResponseWriter, r *http.Request) {
	if h.tasks == nil {
		http.Error(w, "ToolTaskStore is not configured", http.StatusServiceUnavailable)
		return
	}
	subscriber, ok := h.tasks.(types.ToolTaskSubscriber)
	if !ok {
		http.Error(w, "ToolTaskStore does not support subscriptions", http.StatusNotImplemented)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	events, err := subscriber.Subscribe(r.Context(), taskID)
	if err != nil {
		writeReadError(w, about("task", taskID, err), "event stream for task "+strconv.Quote(taskID))
		return
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// A durable task can sit in one state for minutes — a long command, a tool
	// waiting on a human — so an idle stream here is normal, not a sign the
	// task died. Without a heartbeat an intermediary closes it and the caller
	// never sees the terminal state it subscribed for.
	interval := h.streamHeartbeat
	if interval <= 0 {
		interval = streamHeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if err := writer.WriteComment("ping"); err != nil {
				return
			}
		case task, ok := <-events:
			if !ok {
				return
			}
			if err := writer.WriteTask(task); err != nil {
				return
			}
			if task.Status == types.ToolTaskCompleted ||
				task.Status == types.ToolTaskFailed ||
				task.Status == types.ToolTaskCancelled {
				return
			}
		}
	}
}
