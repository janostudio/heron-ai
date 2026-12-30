package types

import (
	"context"
	"errors"
	"time"
)

// ErrToolTaskNotFound reports that a durable Tool task is not in the store.
//
// It lives here rather than beside the file-backed store because two layers
// need to agree on it: the store reports it, and the flow runtime decides from
// it whether a session parked on that task can still be resumed. A caller that
// treated every read error as "gone" would turn a transient IO failure into an
// unrecoverable session.
var ErrToolTaskNotFound = errors.New("tool task not found")

// CurrentAgentCheckpointVersion is the on-disk Agent checkpoint schema
// version. Older versions remain readable when their compatibility metadata
// is absent; future versions must not be resumed silently.
const CurrentAgentCheckpointVersion = 2

// AgentBudget is the execution budget for one AgentTurn. Zero means no
// explicit limit for that dimension.
type AgentBudget struct {
	// Removed keys, kept so the loader rejects them instead of ignoring them.
	MaxModelRounds  int    `yaml:"max_model_rounds,omitempty" json:"max_model_rounds,omitempty"`
	MaxToolCalls    int    `yaml:"max_tool_calls,omitempty" json:"max_tool_calls,omitempty"`
	MaxWallTime     string `yaml:"max_wall_time,omitempty" json:"max_wall_time,omitempty"`
	MaxInputTokens  int    `yaml:"max_input_tokens,omitempty" json:"max_input_tokens,omitempty"`
	MaxOutputTokens int    `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	MaxFileChanges  int    `yaml:"max_file_changes,omitempty" json:"max_file_changes,omitempty"`
	MaxToolOutput   int    `yaml:"max_tool_output,omitempty" json:"max_tool_output,omitempty"`
}

// AgentBudgetUsage is the cumulative usage recorded in a checkpoint.
type AgentBudgetUsage struct {
	ModelRounds  int       `json:"model_rounds"`
	ToolCalls    int       `json:"tool_calls"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	FileChanges  int       `json:"file_changes"`
	ToolOutput   int       `json:"tool_output"`
	StartedAt    time.Time `json:"started_at"`
}

// AgentPendingInput describes why an AgentTurn is waiting for user input.
//
// Two shapes coexist. A single question with Options is the conversational
// form ("which port?"); Fields is the form form, where one request asks for
// several values at once and the answer is a map rather than a choice. Keeping
// both on one struct means a caller reads one field set regardless of shape,
// and an older checkpoint that only knows Question/Options still decodes.
type AgentPendingInput struct {
	Question    string              `json:"question,omitempty"`
	Options     []string            `json:"options,omitempty"`
	Header      string              `json:"header,omitempty"`
	MultiSelect bool                `json:"multi_select,omitempty"`
	Fields      []PendingInputField `json:"fields,omitempty"`
}

// PendingInputField is one value a structured request is asking for.
//
// Type is deliberately a small closed set: the engine validates it, and the
// renderer only has to know how to draw these. An empty Type means "string",
// which is what a model writes when it omits the field.
type PendingInputField struct {
	Name        string   `json:"name"`
	Type        string   `json:"type,omitempty"`
	Description string   `json:"description,omitempty"`
	Options     []string `json:"options,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Default     string   `json:"default,omitempty"`
}

type AgentPendingApproval struct {
	RequestID    string         `json:"request_id"`
	CallID       string         `json:"call_id,omitempty"`
	CheckpointID string         `json:"checkpoint_id,omitempty"`
	ToolCallID   string         `json:"tool_call_id"`
	ToolName     string         `json:"tool_name"`
	Arguments    map[string]any `json:"arguments,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	RequestedAt  time.Time      `json:"requested_at,omitempty"`
	Channel      string         `json:"channel,omitempty"`
}

type AgentCheckpointCompatibility struct {
	AgentConfigHash   string `json:"agent_config_hash,omitempty"`
	ModelFingerprint  string `json:"model_fingerprint,omitempty"`
	ToolSchemaHash    string `json:"tool_schema_hash,omitempty"`
	PromptVersion     string `json:"prompt_version,omitempty"`
	ContextPolicyHash string `json:"context_policy_hash,omitempty"`
}

type AgentPendingTool struct {
	TaskID     string `json:"task_id"`
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
}

// AgentLoopState is the minimal durable state needed to continue long
// AgentTurns without losing completion evidence or loop safety counters.
// The complete transcript remains in session history and the bounded active
// messages remain in AgentCheckpoint.Messages.
type AgentLoopState struct {
	LastToolSignature string   `json:"last_tool_signature,omitempty"`
	SameToolCalls     int      `json:"same_tool_calls,omitempty"`
	NoProgressRounds  int      `json:"no_progress_rounds,omitempty"`
	SameModelTexts    int      `json:"same_model_texts,omitempty"`
	UsedTools         []string `json:"used_tools,omitempty"`
	SuccessfulTools   []string `json:"successful_tools,omitempty"`

	// FailureStreaks carries the per-tool/error-class consecutive failure
	// counts across a checkpoint resume; without it a resumed turn would
	// restart the counter and an identical failing loop could outlive the cap.
	FailureStreaks map[string]int `json:"failure_streaks,omitempty"`
	// SoftenedFailures remembers the failure keys that already received their
	// one warning; without it a resumed turn would warn again instead of
	// stopping on the second trip.
	SoftenedFailures map[string]bool `json:"softened_failures,omitempty"`
}

// PendingToolTask is the Team-level view of an Agent checkpoint waiting for
// an asynchronous Tool. A Team may have more than one of these at the same
// time when independent Agent Calls are executed in parallel.
type PendingToolTask struct {
	CallID       string     `json:"call_id"`
	CallTurnID   string     `json:"call_turn_id,omitempty"`
	AgentID      string     `json:"agent_id,omitempty"`
	AgentTurnID  string     `json:"agent_turn_id,omitempty"`
	TaskID       string     `json:"task_id"`
	CheckpointID string     `json:"checkpoint_id"`
	Status       TurnStatus `json:"status"`
}

// AgentCheckpoint is the resumable pointer for one AgentTurn. Messages are
// the bounded Active Context; the complete transcript remains in the session
// event stream.
type AgentCheckpoint struct {
	Version         int                          `json:"version"`
	ID              string                       `json:"id"`
	FlowSessionID   string                       `json:"flow_session_id,omitempty"`
	TeamID          string                       `json:"team_id,omitempty"`
	TeamTurnID      string                       `json:"team_turn_id,omitempty"`
	CallID          string                       `json:"call_id,omitempty"`
	AgentID         string                       `json:"agent_id,omitempty"`
	AgentTurnID     string                       `json:"agent_turn_id,omitempty"`
	Attempt         int                          `json:"attempt,omitempty"`
	RecoveryOf      string                       `json:"recovery_of,omitempty"`
	Status          TurnStatus                   `json:"status"`
	Error           string                       `json:"error,omitempty"`
	NextRound       int                          `json:"next_round"`
	LastText        string                       `json:"last_text,omitempty"`
	Messages        []Message                    `json:"messages,omitempty"`
	Usage           TokenUsage                   `json:"usage"`
	BudgetUsage     AgentBudgetUsage             `json:"budget_usage"`
	WorkspaceOps    []WorkspaceOperation         `json:"workspace_ops,omitempty"`
	PendingInput    *AgentPendingInput           `json:"pending_input,omitempty"`
	PendingApproval *AgentPendingApproval        `json:"pending_approval,omitempty"`
	PendingTool     *AgentPendingTool            `json:"pending_tool,omitempty"`
	LoopState       AgentLoopState               `json:"loop_state,omitempty"`
	Compatibility   AgentCheckpointCompatibility `json:"compatibility,omitempty"`
	CreatedAt       time.Time                    `json:"created_at"`
	UpdatedAt       time.Time                    `json:"updated_at"`
}

type ToolTaskStatus string

const (
	ToolTaskQueued    ToolTaskStatus = "queued"
	ToolTaskRunning   ToolTaskStatus = "running"
	ToolTaskCompleted ToolTaskStatus = "completed"
	ToolTaskFailed    ToolTaskStatus = "failed"
	ToolTaskCancelled ToolTaskStatus = "cancelled"
)

type ToolTask struct {
	Version       int            `json:"version"`
	ID            string         `json:"id"`
	FlowSessionID string         `json:"flow_session_id,omitempty"`
	TeamID        string         `json:"team_id,omitempty"`
	TeamTurnID    string         `json:"team_turn_id,omitempty"`
	CallTurnID    string         `json:"call_turn_id,omitempty"`
	AgentTurnID   string         `json:"agent_turn_id,omitempty"`
	CallID        string         `json:"call_id,omitempty"`
	ToolCallID    string         `json:"tool_call_id"`
	ToolName      string         `json:"tool_name"`
	Arguments     map[string]any `json:"arguments,omitempty"`
	Status        ToolTaskStatus `json:"status"`
	Progress      float64        `json:"progress,omitempty"`
	Message       string         `json:"message,omitempty"`
	Result        *ToolResult    `json:"result,omitempty"`
	Error         string         `json:"error,omitempty"`
	RestartSafe   bool           `json:"restart_safe,omitempty"`
	// OwnerPID/OwnerHost identify the process that started the task. Startup
	// recovery runs in every process that opens the workspace, so it must not
	// mark a running task failed while its owner is still alive: a second
	// process sharing the workspace would otherwise fail work the server is
	// still doing. Empty on tasks written before these fields existed.
	OwnerPID  int    `json:"owner_pid,omitempty"`
	OwnerHost string `json:"owner_host,omitempty"`
	// Acknowledged records that the caller has summarised this task's result.
	// It is written by the runtime after the summary turn finishes, not by the
	// model: a finished task that is never retired keeps reappearing in the
	// caller's task ledger, and gets summarised a second time.
	//
	// It lives on the task rather than on the Team instance because "the result
	// has been consumed" is a fact about the result, and one Team instance can
	// serve several dispatches over its life.
	Acknowledged bool       `json:"acknowledged,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// AgentTranscript is the running conversation of one Agent inside one Flow
// session.
//
// It differs from AgentCheckpoint in both lifetime and granularity: a checkpoint
// is a resume point of a single turn and is only written when a turn stops
// mid-flight; a transcript is the conversation itself, written when a turn
// finishes and read back by the next one. Its ID is stable for the whole
// session, so a wake-up appends to the same message list the previous turn
// wrote instead of rebuilding a transcript from events.
type AgentTranscript struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	// FlowSessionID scopes the conversation to one session.
	FlowSessionID string `json:"flow_session_id"`
	// TeamID and CallID name the Agent inside the session: a Team may run
	// several calls, each with its own conversation.
	TeamID      string `json:"team_id,omitempty"`
	CallID      string `json:"call_id,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	AgentTurnID string `json:"agent_turn_id,omitempty"`
	// SystemHash detects an Agent definition change between turns. A transcript
	// written under a different system prompt is kept, but its system message
	// is replaced: the rules changed, the conversation above it did not.
	SystemHash string    `json:"system_hash,omitempty"`
	Messages   []Message `json:"messages"`
	// LastTurnID is the turn that last appended to this transcript, so a retry
	// of the same turn does not append its input twice.
	LastTurnID string `json:"last_turn_id,omitempty"`
	// Appended records which messages were already folded into the transcript,
	// so a record handed over again on a later turn is not repeated.
	Appended  map[string]bool `json:"appended,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// AgentTranscriptStore persists one Agent's conversation per Flow session.
type AgentTranscriptStore interface {
	Save(ctx context.Context, transcript AgentTranscript) error
	Load(ctx context.Context, id string) (*AgentTranscript, error)
}

// AgentTranscriptPruner is the optional half of AgentTranscriptStore that can
// forget a conversation. A recall drops the cached transcript so the next turn
// rebuilds it from the event log, which is the only path that knows about the
// recalled turn.
//
// It is separate from AgentTranscriptStore because a store without it still
// works: recall then leaves the cache alone and the rebuilt history is no
// worse than the cached one, only later.
type AgentTranscriptPruner interface {
	// Prune deletes the named transcripts and returns how many were removed.
	// A missing transcript is not an error.
	Prune(ctx context.Context, ids []string) (int, error)
}

type ToolTaskStore interface {
	Save(ctx context.Context, task ToolTask) error
	Load(ctx context.Context, id string) (*ToolTask, error)
	List(ctx context.Context) ([]ToolTask, error)
	Delete(ctx context.Context, id string) error
}

// ToolTaskSubscriber is an optional live update stream for a durable task.
// Implementations should publish the current task after subscription and
// never make task execution wait for a slow subscriber.
type ToolTaskSubscriber interface {
	Subscribe(ctx context.Context, id string) (<-chan ToolTask, error)
}

// ToolTaskProgressUpdater is an optional externally-driven progress hook for
// long-running Tools. The durable task remains the source of truth.
type ToolTaskProgressUpdater interface {
	UpdateProgress(ctx context.Context, id string, progress float64, message string) error
}

type ToolTaskCanceller interface {
	Cancel(ctx context.Context, id string) error
}

// AgentCheckpointStore persists checkpoints independently from the Agent
// loop. It can be backed by files, a database, or an in-memory test store.
type AgentCheckpointStore interface {
	Save(ctx context.Context, checkpoint AgentCheckpoint) error
	Load(ctx context.Context, id string) (*AgentCheckpoint, error)
	List(ctx context.Context) ([]AgentCheckpoint, error)
	Delete(ctx context.Context, id string) error
}
