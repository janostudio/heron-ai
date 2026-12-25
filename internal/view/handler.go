package view

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/knowledge"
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
	// factsOnce builds factSourceInstance lazily: one FileFactSource per handler
	// keeps its session replays reusable and inside the shared memory budget.
	factsOnce          sync.Once
	factSourceInstance *eval.FileFactSource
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

// Close releases what the handler caches: the derived record cache with its
// budget listener, and the fact source's replay cache. The process calls it on
// shutdown; a handler dropped without it leaves its listener in the shared
// budget for the rest of the run. A closed handler is not used again.
func (h *Handler) Close() {
	if h == nil {
		return
	}
	if h.records != nil {
		h.records.close()
	}
	// Waiting on the once keeps this safe against a request that is building
	// the source right now; when nothing built it yet the constructor is cheap
	// and its cache is released immediately below.
	h.factsOnce.Do(func() {})
	if h.factSourceInstance != nil {
		h.factSourceInstance.Release()
	}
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
	// ReplyTaskKey names the task a message written from a task view replies
	// to. The message still targets the entry Team; the task travels as a
	// hidden reply_task context block so the entry can continue that task.
	ReplyTaskKey string `json:"reply_task_key,omitempty"`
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
