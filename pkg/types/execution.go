package types

import (
	"context"
	"errors"
)

// AgentRequest is the explicit input to one AgentTurn executed by an Agent
// Call. It contains the call responsibility and the
// collaboration context visible to the Agent. The business payload remains
// inside SharedRecord.Data.
//
// No wire contract: this is an input struct, passed in-process from the call
// executor to TurnLoop.Run. Nothing serializes it and nothing embeds it, so
// these field names are free to change. If it ever starts being persisted,
// it becomes part of the published contract and needs the same treatment as
// CallResult below.
type AgentRequest struct {
	FlowSessionID string
	FlowTurnID    string
	TeamID        string
	// TeamSessionID is the Team instance this turn belongs to. Transcripts are
	// keyed by it, so two isolated instances of the same Team get separate
	// conversations while a shared instance keeps the historical key.
	TeamSessionID      string
	TeamTurnID         string
	CallID             string
	CallTurnID         string
	AgentID            string
	AgentTurnID        string
	Attempt            int
	// FreshContext starts this turn from its rendered prompt alone: the Team
	// instance keeps its task identity and records, but the transcript of its
	// earlier turns is not carried back into the conversation. A Team dispatch
	// sets it through params.fresh_context for a new phase of the same task
	// whose earlier work is already summarised by records.
	FreshContext       bool
	RecoveryOf         string
	ResumeCheckpointID string
	ResumeTaskID       string
	ResumeApprovalID   string
	ResumeApproval     *HITLResponse
	// StateConfig carries the owning team's State bounds to the State tool.
	StateConfig   StateConfig
	ContextBlocks []ContextBlock
	Variables     map[string]string
	// MaxAgentRounds is the maximum number of model/tool loop iterations
	// allowed inside this one AgentTurn.
	MaxAgentRounds   int
	MaxParallelTools int
	// AllowedTeams is the set of Teams this Agent may hand work to, projected
	// from its Flow binding's can_activate. It is the visibility rule: an Agent
	// sees only the edges leaving its own node, so one Agent definition is
	// granted different reach in different Flows.
	AllowedTeams []string
	// Steering is polled before every model round. A user message that arrived
	// while this turn was running joins the conversation there, so a correction
	// lands before the next decision instead of after the answer it contradicts.
	Steering SteeringSource
	// ConditionalRules are the rules whose applicability depends on the paths
	// this turn touches. Resident rules are already in the system prompt; these
	// are injected when a tool call touches a matching path, so a definition can
	// carry directory contracts without paying for them on every turn.
	ConditionalRules []ConditionalRule
}

// SteeringInput is one user message handed to a turn that is already running.
//
// The alternatives are both worse: refusing it makes the user wait, and storing
// it for after the turn finishes makes them wait behind work they may have just
// invalidated ("stop, look at this"). MessageID ties the input to the mailbox
// record it came from, so the stored copy can be marked delivered rather than
// run a second time as its own turn.
type SteeringInput struct {
	MessageID string
	Blocks    []ContextBlock
}

// SteeringSource is polled by the Agent loop before each model round. It returns
// the messages that arrived since the previous poll, and nil when there are none.
type SteeringSource func() []SteeringInput

// AgentResult is the result of one Agent execution.
//
// No wire contract: AgentResult never reaches the event stream. It is an
// in-process handoff from TurnLoop to its caller, and every caller copies
// the fields it needs into CallResult (see internal/runtime/call/agent.go
// and internal/agent/spawn.go) or into a checkpoint. Nothing marshals this
// struct as a whole, so these field names are free to change.
//
// If you ever do persist it, it becomes part of the published contract and
// needs the same treatment as CallResult below.
//
// PendingInput is carried from the ToolResult that asked, not re-derived from
// Reply: a tool that already knows its fields should not have them serialised
// to JSON and parsed back just to reach the checkpoint, and a parser only ever
// recovers the fields it was taught.
type AgentResult struct {
	Status          TurnStatus
	Reply           string
	Parsed          any
	Next            *Route
	Usage           TokenUsage
	Requests        []ModelRequestStats
	WorkspaceOps    []WorkspaceOperation
	ToolCalls       int
	Error           string
	Checkpoint      *AgentCheckpoint
	TaskID          string
	PendingInput    *AgentPendingInput
	PendingApproval *AgentPendingApproval
	Approval        *HITLResponse
}

// ContextBlock is a structured, bounded input unit before PromptRenderer
// converts it into model messages.
// ContextBlockTaskLedger is the block kind that carries a caller's outstanding
// tasks. Shared so the producer (the flow) and the renderer (the prompt) cannot
// drift on the spelling.
const ContextBlockTaskLedger = "task_ledger"

// ContextBlockContinuableTasks is the block kind that carries the isolated
// tasks a caller already dispatched, including finished and closed ones. It
// exists so a follow-up can continue the same task_key through continue_of
// instead of opening a new task instance once the task ledger has dropped it.
const ContextBlockContinuableTasks = "continuable_tasks"

// ContextBlockStateTodo is the block kind that carries an Agent's unfinished
// next_steps from its own State. State is not loaded into the prompt, so a
// todo list the agent never remembers to list is not a todo list; this block
// puts the open items in front of it each turn.
const ContextBlockStateTodo = "state_todo"

// ContextBlockTurnOrigin is the block kind that tells the model why this turn
// exists: the caller spoke, a dispatched team reported back, a paused tool
// resumed, or the session woke itself. A session runs several turns per user
// message, and the input text alone cannot distinguish them — every wake-up
// carries the same user sentence again.
const ContextBlockTurnOrigin = "turn_origin"

// ContextBlockSessionEnv is the block kind that names the session this turn
// belongs to: the flow/team session ids and the session temporary directory,
// the same values a Bash process receives as HERON_* environment variables.
// Without it a model addressing `.agents/data/sessions/<flow_session_id>/tmp/`
// has to guess the id instead of reading it.
const ContextBlockSessionEnv = "session_env"

// ContextBlockReadFiles is the block kind that lists the files this session
// already opened and the revision each last call left behind. Compaction folds
// the tool results that carried the file contents; this block is rebuilt every
// turn, so the model knows what it has read instead of opening the same files
// again.
const ContextBlockReadFiles = "read_files"

// ContextBlockReplyTask is the block kind a message written from a task view
// carries: the message still goes to the Flow's entry Team, and this block
// names the task it replies to. The renderer puts it in the harness reminder
// (a <system-reminder>), so the model sees it as context rather than as words
// the user typed.
const ContextBlockReplyTask = "reply_task"

// Context block placements and stabilities. Shared rather than spelled in each
// producer: the renderer switches on placement to decide which message a block
// travels in, and the ordering rule switches on stability to decide how far up
// the prompt it may sit. Two consumers reading one vocabulary is what keeps a
// block from being annotated in one place and placed by another.
const (
	ContextPlacementSystem = "system"
	ContextPlacementUser   = "user"

	ContextStabilityStable     = "stable"
	ContextStabilitySemiStable = "semi_stable"
	ContextStabilityDynamic    = "dynamic"
)

type ContextBlock struct {
	ID           string        `yaml:"id,omitempty" json:"id,omitempty"`
	Kind         string        `yaml:"kind" json:"kind"`
	Text         string        `yaml:"text" json:"text"`
	Parts        []ContentPart `yaml:"parts,omitempty" json:"parts,omitempty"`
	Source       string        `yaml:"source,omitempty" json:"source,omitempty"`
	Placement    string        `yaml:"placement,omitempty" json:"placement,omitempty"` // system | user
	Stability    string        `yaml:"stability,omitempty" json:"stability,omitempty"` // stable | semi_stable | dynamic
	Priority     int           `yaml:"priority,omitempty" json:"priority,omitempty"`
	MaxChars     int           `yaml:"max_chars,omitempty" json:"max_chars,omitempty"`
	Sensitive    bool          `yaml:"sensitive,omitempty" json:"sensitive,omitempty"`
	Compressible bool          `yaml:"compressible,omitempty" json:"compressible,omitempty"`
}

// CallRequest is the normalized input passed to one Team call executor.
//
// No wire contract: same as AgentRequest, this is an in-process input
// struct. Only selected fields are copied into event payloads, never the
// struct as a whole, so these field names are free to change. If it ever
// starts being persisted, it needs the same treatment as CallResult below.
type CallRequest struct {
	FlowSession        FlowSession
	FlowTurn           FlowTurn
	TeamSession        TeamSession
	TeamTurn           TeamTurn
	Call               Call
	AgentDefinition    *AgentConfig
	Input              string
	ContextBlocks      []ContextBlock
	Records            []SharedRecord
	DispatchParams     map[string]string
	Variables          map[string]string
	CallTurnID         string
	AgentTurnID        string
	Attempt            int
	RecoveryOf         string
	ResumeCheckpointID string
	ResumeTaskID       string
	ResumeApprovalID   string
	ResumeApproval     *HITLResponse
	Limits             RuntimeLimits
	StateConfig        StateConfig
	// AllowedTeams is this Team's can_activate: what the calls in it may hand
	// work to.
	AllowedTeams []string
	// Steering reaches through to the Agent's loop; the Flow owns the inbox.
	Steering SteeringSource
	// ConditionalRules are the referenced rules that declare paths. The Flow
	// resolves scope and body; the Agent loop matches them against the paths its
	// tools touch.
	ConditionalRules []ConditionalRule
}

// CallResult is the normalized result returned by an Agent, Command, or
// Webhook executor.
//
// Wire contract: CallResult is persisted verbatim as the `call_result`
// payload of `session.agent_turn.completed` / `session.command_turn.completed` /
// `session.webhook_turn.completed` events in team.jsonl, and nested inside the
// `team_result` payload's `call_results` map. That event stream is the fact
// source external consumers read token usage from, so the JSON names below
// are a published contract: adding a field is fine, renaming one is a
// breaking change for those parsers.
//
// Go field names are exported identifiers and stay PascalCase; the json tags
// carry the wire format, which is snake_case like the rest of pkg/types. The
// two are independent — a tag rename changes the payload, a field rename
// changes Go code — so there is no reason for the wire format to inherit Go's
// naming. `callResultWireFields` in execution_json_test.go pins the set.
type CallResult struct {
	Status       TurnStatus           `json:"status"`
	Reply        string               `json:"reply"`
	CallTurnID   string               `json:"call_turn_id"`
	AgentID      string               `json:"agent_id"`
	Records      []SharedRecord       `json:"records"`
	Next         *Route               `json:"next"`
	Usage        TokenUsage           `json:"usage"`
	Requests     []ModelRequestStats  `json:"requests"`
	WorkspaceOps []WorkspaceOperation `json:"workspace_ops"`
	ToolCalls    int                  `json:"tool_calls"`
	Error        string               `json:"error"`
	CheckpointID string               `json:"checkpoint_id"`
	Checkpoint   *AgentCheckpoint     `json:"checkpoint"`
	TaskID       string               `json:"task_id"`
	// PendingInput mirrors PendingApproval: a turn can stop for a person in two
	// ways, and both must survive into the event payload. Without it a reader has
	// to dig into Checkpoint — a resumable-internals shape — to find the question.
	PendingInput    *AgentPendingInput    `json:"pending_input,omitempty"`
	PendingApproval *AgentPendingApproval `json:"pending_approval"`
	Approval        *HITLResponse         `json:"approval"`
}

// ModelRequestStats is a privacy-preserving summary of one request sent to a
// model provider. It records structure, hashes, local estimates, and provider
// usage without persisting the full prompt by default.
type ModelRequestStats struct {
	Round                 int        `json:"round"`
	MessageCount          int        `json:"message_count"`
	MediaPartCount        int        `json:"media_part_count,omitempty"`
	SystemChars           int        `json:"system_chars"`
	UserChars             int        `json:"user_chars"`
	AssistantChars        int        `json:"assistant_chars"`
	ToolMessageChars      int        `json:"tool_message_chars"`
	ToolSchemaCount       int        `json:"tool_schema_count"`
	EstimatedPromptTokens int        `json:"estimated_prompt_tokens"`
	PromptHash            string     `json:"prompt_hash,omitempty"`
	StablePrefixHash      string     `json:"stable_prefix_hash,omitempty"`
	ToolSchemaHash        string     `json:"tool_schema_hash,omitempty"`
	Compacted             bool       `json:"compacted,omitempty"`
	Usage                 TokenUsage `json:"usage"`
	// DurationMS is the wall-clock time this single provider call took. A
	// retried attempt appears as its own entry, so the value never spans
	// attempts.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Model is the actual model name that produced this request, which may
	// differ from the configured primary when fallback was triggered.
	Model string `json:"model,omitempty"`
	// FinishReason is the provider's stop reason for this request ("stop",
	// "tool_calls", "length", …). Without it a persisted request looks the
	// same whether the model answered, asked for a tool, or was truncated,
	// which makes an empty or looping reply impossible to tell apart after
	// the fact.
	FinishReason string `json:"finish_reason,omitempty"`
	// PrefixCommonMessages is how many leading messages of this request are
	// byte-identical to what the provider has already received — the previous
	// round's request, or for a turn's first round the transcript it continues.
	// A prefix cache can only match that far. FirstDiffIndex is the index of the
	// first message that differs, or -1 when the request only appends. They
	// locate a prefix break without persisting prompt text or a hash list.
	PrefixCommonMessages int `json:"prefix_common_messages"`
	FirstDiffIndex       int `json:"first_diff_index"`
}

// CallExecutorProvider executes exactly one V1 call type.
type CallExecutorProvider interface {
	Type() CallType
	Execute(ctx context.Context, req CallRequest) (CallResult, error)
}

// TeamTurnRequest is the input to TeamRuntime.
type TeamTurnRequest struct {
	FlowSession  FlowSession
	FlowTurn     FlowTurn
	TeamSession  TeamSession
	TeamTurn     TeamTurn
	Binding      FlowTeamBinding
	Team         Team
	AllowedTeams []string
	// CarriedRecords are records the dispatcher handed to this Team explicitly;
	// every call receives them regardless of its declared inputs.
	CarriedRecords       []SharedRecord
	Input                string
	ContextBlocks        []ContextBlock
	Records              []SharedRecord
	DispatchParams       map[string]string
	Limits               RuntimeLimits
	ResumeCallID         string
	ResumeCheckpointID   string
	ResumeInput          string
	ResumeCallTurnID     string
	ResumeTaskID         string
	ResumeApprovalID     string
	ResumeApproval       *HITLResponse
	ResumeCompletedCalls []string
	ResumeResults        map[string]CallResult
	ResumeCalls          map[string]TeamCallResume
	// Steering is handed to every Agent call in this turn: input that arrives
	// mid-turn belongs to the running conversation, not to a later turn.
	Steering SteeringSource
}

// TeamCallResume identifies the checkpoint that must be resumed for one
// waiting Agent Call. It is intentionally a map entry rather than a single
// field because a Team can wait on several asynchronous Agent Tools.
type TeamCallResume struct {
	CallTurnID   string        `json:"call_turn_id,omitempty"`
	CheckpointID string        `json:"checkpoint_id,omitempty"`
	TaskID       string        `json:"task_id,omitempty"`
	ApprovalID   string        `json:"approval_id,omitempty"`
	Approval     *HITLResponse `json:"approval,omitempty"`
}

// TeamTurnResult is the normalized result of one TeamTurn.
//
// Wire contract, same rules as CallResult: persisted verbatim as the
// `team_result` payload of the team waiting events, and it embeds CallResult
// values in `call_results`. Go identifiers stay PascalCase, json tags carry
// snake_case — a tag rename changes the payload only, so the wire format does
// not inherit Go naming. `teamTurnResultWireFields` in execution_json_test.go
// pins the set.
type TeamTurnResult struct {
	Turn             TeamTurn               `json:"turn"`
	Reply            string                 `json:"reply"`
	Records          []SharedRecord         `json:"records"`
	CallResults      map[string]CallResult  `json:"call_results"`
	PendingToolTasks []PendingToolTask      `json:"pending_tool_tasks"`
	PendingApprovals []AgentPendingApproval `json:"pending_approvals"`
	Usage            TokenUsage             `json:"usage"`
	Next             *Route                 `json:"next"`
	Error            string                 `json:"error"`
}

// TeamRuntime executes a TeamTurn.
type TeamRuntime interface {
	Run(ctx context.Context, req TeamTurnRequest) (TeamTurnResult, error)
}

// StartFlowRequest starts or addresses a FlowSession.
type StartFlowRequest struct {
	FlowID        string
	Input         string
	ContextBlocks []ContextBlock
}

// FlowTurnResult contains the user-visible result of one FlowTurn and the
// TeamTurns it caused.
//
// Two different wire surfaces, and it is important not to confuse them:
//
//   - Not part of the event stream contract. Unlike CallResult and
//     TeamTurnResult, this struct is never written to flow.jsonl / team.jsonl.
//     The flow layer emits its own payload fields, so these names carry no
//     jsonl compatibility obligation.
//   - But it IS an HTTP response contract. internal/view/handler.go encodes
//     it directly with json.NewEncoder in the start / handle / resume /
//     status / approval / recovery endpoints, so clients of the HTTP view
//     API do see these names. Renaming a field is a breaking change for
//     those HTTP clients even though it is harmless for jsonl.
//
// Tags are snake_case like the rest of pkg/types; Go identifiers stay
// PascalCase. `flowTurnResultWireFields` in execution_json_test.go pins the
// set.
//
// Forward-looking hazard: FlowTurnResult currently has no Usage field. Flow
// level token usage is computed on the consumer side by summing
// TeamTurnResult.Usage, which does not include consumption from spawned
// child tasks. If a future change makes the flow layer aggregate usage from
// the event stream instead and puts it here, this struct stops being
// jsonl-invisible and its field names become part of the published event
// contract too. At that point re-check the pinned set: a new Usage field
// needs a tag before that change ships, not after.

// UserDelivery is one mailbox result addressed to the user.
type UserDelivery struct {
	MessageID string `json:"message_id,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	Text      string `json:"text"`
}

type FlowTurnResult struct {
	Session          FlowSession            `json:"session"`
	Turn             FlowTurn               `json:"turn"`
	TeamResults      []TeamTurnResult       `json:"team_results"`
	PendingToolTasks []PendingToolTask      `json:"pending_tool_tasks"`
	PendingApprovals []AgentPendingApproval `json:"pending_approvals"`
	Records          []SharedRecord         `json:"records"`
	// Deliveries are mailbox results that must reach the user as their own
	// messages, attributed to the Team that produced them. The engine does not
	// judge whether the coordinating reply already covered them: a result is a
	// first-class delivery, and the model's reply is commentary on top of it.
	Deliveries []UserDelivery `json:"deliveries,omitempty"`
	// Queued is set when the message arrived while the session was still
	// running: it was stored, not executed, and the current turn will start it
	// as soon as it finishes. The caller should tell the user it was received
	// rather than treat this as the answer.
	Queued bool `json:"queued,omitempty"`
	// Steered is set when the message was handed to a turn that is still
	// running, so it takes effect within that turn rather than after it.
	Steered bool `json:"steered,omitempty"`
	// Duplicate is set when an event carried an idempotency key already
	// consumed: nothing was started, and the caller should treat the delivery
	// as handled.
	Duplicate bool   `json:"duplicate,omitempty"`
	Reply     string `json:"reply"`
	// FinalReply is the reply of the hop that ended the turn — the Team that
	// handed the result back to nobody (no activator) or to the user. Reply
	// is the concatenation of every Team's reply in the turn, which includes
	// intermediate hops; FinalReply is the only one meant for the caller.
	FinalReply string `json:"final_reply,omitempty"`
	// FinalReplyFromEntry records whether FinalReply came from a hop that had
	// nobody to hand the result to — the entry Team answering the user. A
	// mailbox turn whose intermediate hops end up dispatching the entry Team
	// is still an answer, even though the turn itself was woken by a mailbox.
	FinalReplyFromEntry bool `json:"-"`
	// FinalReplyTeam is the Team whose reply became FinalReply. Consumers that
	// attribute a message to its producer need this: the turn's Origin only says
	// how the turn was woken ("mailbox" means a mailbox message woke it), never
	// who produced the text.
	FinalReplyTeam string `json:"final_reply_team,omitempty"`
	Error          string `json:"error"`
}

// TaskSessionOverflow values for RuntimeLimits.TaskSessionOverflow.
const (
	// TaskSessionOverflowQueue waits for an active-instance slot to free up.
	TaskSessionOverflowQueue = "queue"
	// TaskSessionOverflowFail refuses the dispatch immediately (old behaviour).
	TaskSessionOverflowFail = "fail"
)

// RuntimeLimits bounds one FlowSession. These are safety defaults, not a new
// orchestration concept: the flow may still choose any valid static or dynamic
// route within these bounds.
//
// # These are backstops, not throttles
//
// Every field here answers "how do we stop an execution that would otherwise
// never end". None of them is meant to pace normal work. Before adding one,
// three questions must all have an answer:
//
//  1. Is tripping it always a bug? If a legitimate run can reach it, the
//     value is too low or the check belongs somewhere else.
//  2. Is the threshold at least 3x the P99 legitimate count? The defaults
//     below are deliberately loose for this reason: a Flow may hand work
//     back and forth many times (an owner re-dispatching a fixer after a
//     failed test, a reviewer sending work back for changes) and must not
//     trip a limit while doing normal work.
//  3. Can the failure say who looped? A backstop fires at the moment the
//     system has stopped working, so the message is the only diagnostic the
//     reader has left. "exceeded N" without the cycle is not actionable.
//
// Anything that fails question 1 is a concurrency bound, not a backstop:
// express it as queueing (see MaxParallel*) rather than failure.
//
// A fourth rule follows from the same reasoning: never count over the whole
// session unless the thing being counted is itself session-scoped. A session
// total accumulates across unrelated user requests, so a legitimately long
// conversation eventually exhausts it — which is a throttle wearing a
// backstop's clothes.
//
// # The counting window is not uniform
//
// Every field below states its own window and what happens when it trips,
// because two of them are easy to misread:
//
//   - MaxTeamTurns is per FlowTurn only. A session-wide counterpart was
//     removed on purpose: it capped how many turns a *user* could have in one
//     conversation.
//
// Read the field's own comment before changing a value.
type RuntimeLimits struct {
	// MaxTeamTurns bounds how many TeamTurns one FlowTurn may run, counted
	// per turn. Exceeding it fails that turn with "flow turn exceeded max
	// team turns"; the session may start a new turn afterwards.
	//
	// There is deliberately no session-wide counterpart. A session total
	// marks new messages dead once the session has started that many rounds
	// in total, which caps how many turns a *user* may have in one
	// conversation — a long-running session would eventually stop accepting
	// input. A run-away chain is bounded by this per-turn limit together with
	// the per-TeamTurn and per-AgentTurn limits below.
	MaxTeamTurns int `json:"max_team_turns"`

	// MaxCallsPerTeamTurn bounds the Calls one TeamTurn may execute, counted
	// per TeamTurn. Exceeding it does not fail the turn: the Team routes
	// NextCoordinate so its activator decides what to do next.
	MaxCallsPerTeamTurn int `json:"max_calls_per_team_turn"`

	// MaxAgentRounds is the default model/tool iteration limit for an
	// AgentTurn. An Agent's loop.max_rounds wins when it sets one; this value
	// applies only when the definition leaves it unset.
	MaxAgentRounds int `json:"max_agent_rounds"`

	// MaxParallel bounds how many things run at once at any scheduling point:
	// Teams within one batch, Calls within one TeamTurn, and Tool calls within
	// one AgentTurn. Excess items are deferred to the next batch, not dropped.
	MaxParallel int `json:"max_parallel"`

	// MaxActiveTeamSessions bounds how many isolated Team instances one Flow
	// session may keep open. Closed instances do not count, so a long session
	// that finishes its tasks never hits the ceiling.
	MaxActiveTeamSessions int `json:"max_active_team_sessions"`

	// TaskSessionOverflow decides what a Team dispatch does when the session is
	// already at MaxActiveTeamSessions: "queue" waits (up to
	// TaskSessionOverflowTimeoutMs) for an instance to be closed and then
	// proceeds, "fail" returns the ceiling error at once (the old behaviour).
	// The user-started path always fails; only the durable async Team dispatch
	// queues, so a person's turn is never blocked by this ceiling.
	TaskSessionOverflow string `json:"task_session_overflow"`

	// TaskSessionOverflowTimeoutMs bounds how long a queued dispatch waits for
	// an active-instance slot to free up. Default 60000 (60s).
	TaskSessionOverflowTimeoutMs int `json:"task_session_overflow_timeout_ms"`

	// MaxTaskContextDepth bounds how deeply isolated instances may nest: a
	// dispatched task may hand work to another task, but only this far.
	MaxTaskContextDepth int `json:"max_task_context_depth"`

	// MaxCoordinateRetries bounds how often one Team may hand a decision back
	// to its activator (the coordinate route) within a FlowTurn. Counted per
	// Team, per FlowTurn. A Team over the limit has that route skipped; the
	// turn itself is not failed by it.
	MaxCoordinateRetries int `json:"max_coordinate_retries"`
}

func (l RuntimeLimits) WithDefaults() RuntimeLimits {
	if l.MaxTeamTurns <= 0 {
		l.MaxTeamTurns = 100
	}
	if l.MaxCallsPerTeamTurn <= 0 {
		l.MaxCallsPerTeamTurn = 100
	}
	if l.MaxAgentRounds <= 0 {
		l.MaxAgentRounds = 200
	}
	if l.MaxParallel <= 0 {
		l.MaxParallel = 20
	}
	if l.MaxCoordinateRetries <= 0 {
		l.MaxCoordinateRetries = 20
	}
	if l.MaxActiveTeamSessions <= 0 {
		l.MaxActiveTeamSessions = 100
	}
	if l.TaskSessionOverflow == "" {
		l.TaskSessionOverflow = TaskSessionOverflowQueue
	}
	if l.TaskSessionOverflowTimeoutMs <= 0 {
		l.TaskSessionOverflowTimeoutMs = 60000
	}
	if l.MaxTaskContextDepth <= 0 {
		l.MaxTaskContextDepth = 10
	}
	return l
}

// FlowRuntime owns FlowSession and FlowTurn lifecycle.
type FlowRuntime interface {
	Start(ctx context.Context, req StartFlowRequest) (FlowTurnResult, error)
	HandleInput(ctx context.Context, sessionID string, input string) (FlowTurnResult, error)
	Resume(ctx context.Context, sessionID string, input string) (FlowTurnResult, error)
	Cancel(ctx context.Context, sessionID string) error
	Status(ctx context.Context, sessionID string) (FlowSession, error)
}

// SessionStatusRuntime is implemented by a runtime that can answer a session's
// current status without deriving recovery state. Its optional shape mirrors
// the other extensions: a test double that only answers Start/Resume keeps
// working and the caller falls back to Status.
type SessionStatusRuntime interface {
	SessionStatus(ctx context.Context, sessionID string) (FlowSession, error)
}

// Recall errors. They live here rather than in the runtime so the HTTP layer can
// map them to status codes without importing the runtime.
var (
	ErrRecallSessionNotFound = errors.New("session not found")
	ErrRecallTurnNotFound    = errors.New("turn not found")
	ErrRecallNotUserTurn     = errors.New("only a user turn can be recalled")
	ErrRecallNotLatest       = errors.New("only the latest user turn can be recalled")
	ErrRecallRunning         = errors.New("turn is still running; cancel it first")
	ErrRecallPendingApproval = errors.New("turn is waiting for approval")
	ErrRecallCompacted       = errors.New("turn is already folded into a compaction summary")
)

// FlowTurnRecallRequest names the turn to take back. RecallID makes the request
// idempotent: a retry after a dropped response must not write a second
// tombstone.
type FlowTurnRecallRequest struct {
	FlowTurnID string `json:"flow_turn_id"`
	RecallID   string `json:"recall_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	RecalledBy string `json:"recalled_by,omitempty"`
}

// FlowTurnRecallResult is what the page needs to finish the interaction: which
// turns disappeared, and the text to put back in the composer.
type FlowTurnRecallResult struct {
	RecallID       string   `json:"recall_id"`
	Seq            int64    `json:"seq"`
	FlowTurnIDs    []string `json:"flow_turn_ids"`
	Draft          string   `json:"draft"`
	PendingCleanup []string `json:"pending_cleanup,omitempty"`
}

// FlowTurnRecaller is implemented by a runtime that can take back the latest
// user turn.
//
// Separate from FlowRuntime for the same reason the other optional interfaces
// are: a test double that only answers Start/Resume has no conversation to
// forget, and forcing it to implement a refusal would say nothing.
type FlowTurnRecaller interface {
	RecallTurn(ctx context.Context, sessionID string, req FlowTurnRecallRequest) (FlowTurnRecallResult, error)
}

// SessionCreatorWithSource is an optional extension of SessionCreator: it also
// records where the session came from, so a list can tell an IM conversation
// apart from one opened in the page.
type SessionCreatorWithSource interface {
	CreateSessionWithSource(ctx context.Context, flowID, source, sourceRef string) (FlowSession, error)
}

// SessionCreator is implemented by a runtime that can open an empty session.
//
// "New session" and "start the first turn" are two steps for a person: they open
// a blank conversation, then type into it. Without this the only way to create a
// session is to send its first turn, so the page cannot show the conversation
// until that turn has finished — a dispatch can take minutes, and the user is
// left staring at a form.
type SessionCreator interface {
	CreateSession(ctx context.Context, flowID string) (FlowSession, error)
}

// FlowRuntimeStopper is implemented by a runtime that owns background work of
// its own — the wake-up scheduler loop and the turns that loop fires.
//
// It is separate from FlowRuntime rather than a sixth method on it: a stub that
// only answers Start/Resume in a test has no background work to stop, and
// forcing it to spell that out adds a method every implementation would leave
// empty.
type FlowRuntimeStopper interface {
	Stop()
}

// RichFlowRuntime is an optional transport extension for structured content.
// The compatibility-oriented FlowRuntime interface remains string-based.
type RichFlowRuntime interface {
	HandleInputWithContext(ctx context.Context, sessionID, input string, blocks []ContextBlock) (FlowTurnResult, error)
	ResumeWithContext(ctx context.Context, sessionID, input string, blocks []ContextBlock) (FlowTurnResult, error)
}

// AsyncFlowRuntime is implemented by a runtime that accepts a message without
// running the turn inline. The result only says the message was taken (and
// whether it went to the queue); the turn's events arrive on the session
// stream like any other turn.
//
// It exists for callers that already hold a stream: waiting on a second
// connection that carries no data until the turn ends is the same request
// twice, and the second copy is the one an intermediary kills.
type AsyncFlowRuntime interface {
	SubmitInput(ctx context.Context, sessionID string, input string, blocks []ContextBlock) (FlowTurnResult, error)
}

// TriggerInfo identifies the external event a turn was started by. Source and
// EventID together are the idempotency key: a redelivery carries the same pair
// and must not run the event a second time.
type TriggerInfo struct {
	// Kind mirrors the turn origin for callers that only fill this one side
	// ("event" or "schedule"). Empty is read as "event".
	Kind    string `json:"kind,omitempty"`
	Source  string `json:"source,omitempty"`
	EventID string `json:"event_id,omitempty"`
	Type    string `json:"type,omitempty"`
	FiredAt string `json:"fired_at,omitempty"`
	// Payload is the event body: the flow's filter and dispatch mapping read
	// their values from here.
	Payload map[string]any `json:"payload,omitempty"`
}

// UserInput is one message from a person, optionally aimed at a Team.
//
// Team names the Flow-local binding the turn should start at. Empty keeps the
// historical behaviour — the Flow's entry Team. The field is separate from Text
// because the "@name" prefix is only one way to fill it: a client that knows the
// Team can set it directly and never make the engine parse prose.
type UserInput struct {
	Text   string
	Blocks []ContextBlock
	Team   string
	// TaskKey names the isolated instance the message continues, or the key a
	// new instance is created under. Empty on a shared target, which ignores it.
	TaskKey string
	// NewInstance asks for a new isolated instance of Team. A message for an
	// isolated target carries either TaskKey or NewInstance, never neither:
	// the two are different runs of the same Team and only the second one is
	// a continuation of an existing task.
	NewInstance bool
	// Origin says how the turn was started. Empty means "user"; "event" and
	// "schedule" are external triggers and are not answered as if a person
	// asked.
	Origin string
	// Trigger carries the event identity and payload when Origin is "event".
	Trigger *TriggerInfo
	// DispatchParams are the values an event's dispatch mapping resolved to.
	// They travel with the message (and through the mailbox) so a command call
	// in the turn can template a dispatch placeholder.
	DispatchParams map[string]string
}

// TargetedFlowRuntime is implemented by a runtime that can start a turn at a
// named Team instead of the Flow's entry.
//
// It is an optional interface rather than two more methods on RichFlowRuntime /
// AsyncFlowRuntime: transports detect it and fall back to the string entry points
// when it is absent, so a stub runtime in a test keeps compiling.
type TargetedFlowRuntime interface {
	HandleUserInput(ctx context.Context, sessionID string, in UserInput) (FlowTurnResult, error)
	SubmitUserInput(ctx context.Context, sessionID string, in UserInput) (FlowTurnResult, error)
}

// EventFlowRuntime is implemented by a runtime that accepts an external event
// delivery. It is optional for the same reason TargetedFlowRuntime is: a stub
// runtime in a test keeps compiling, and a transport tells "this build cannot
// take events" apart from "this event was refused".
type EventFlowRuntime interface {
	EnqueueEvent(ctx context.Context, sessionID string, in UserInput, async bool) (FlowTurnResult, error)
}

// EventDedupeRuntime reports whether an event delivery's idempotency key was
// already consumed, without touching any session. A transport needs it to answer
// a redelivery for a session that does not exist yet: matching and claiming the
// key first is what keeps a duplicate from opening an empty session.
type EventDedupeRuntime interface {
	EventConsumed(ctx context.Context, source, eventID string) (bool, error)
}

// EventMatchRuntime reports whether the Flow has a subscription that would
// accept an event, without needing a session. A transport asks it before
// creating a session for a delivery, so an event nobody subscribes to (or one
// its filter rejects) is not given an empty session. Optional: a runtime
// without it still creates the session and lets the delivery be filtered there.
type EventMatchRuntime interface {
	EventWouldFire(ctx context.Context, trigger *TriggerInfo) (bool, error)
}

type ApprovalFlowRuntime interface {
	ResumeApproval(ctx context.Context, sessionID, approvalID string, approved bool, reason string) (FlowTurnResult, error)
}

// PendingWorkRuntime is an optional transport extension: it reports work the
// flow event stream does not record. A dispatched Team shows up in flow.jsonl
// only once it answers, so a transport that wants to know whether the session
// still owes a result has to ask — a follow_async subscription that read only
// the events used to close while the Team was still working.
type PendingWorkRuntime interface {
	HasPendingTeamWork(ctx context.Context, sessionID string) bool
}

// AuditableApprovalFlowRuntime accepts the complete approval decision,
// including approver identity and transport metadata. The older
// ApprovalFlowRuntime remains as a compatibility adapter.
type AuditableApprovalFlowRuntime interface {
	ResumeApprovalWithResponse(ctx context.Context, sessionID string, decision HITLResponse) (FlowTurnResult, error)
}
