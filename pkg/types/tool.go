package types

import (
	"context"
	"strings"
)

// ToolExecutionClass controls whether multiple calls returned by one
// ModelCall may run together.
type ToolExecutionClass string

const (
	ToolReadOnly ToolExecutionClass = "read_only"
	ToolSerial   ToolExecutionClass = "serial"
)

// ToolExecutionSpec is the runtime safety declaration for a Tool.
type ToolExecutionSpec struct {
	Class       ToolExecutionClass `yaml:"class" json:"class"`
	MaxParallel int                `yaml:"max_parallel,omitempty" json:"max_parallel,omitempty"`
	Async       bool               `yaml:"async,omitempty" json:"async,omitempty"`
	RestartSafe bool               `yaml:"restart_safe,omitempty" json:"restart_safe,omitempty"`
}

// Tool interface defines the contract for all tools
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, params map[string]any) (*ToolResult, error)
	NeedsApproval() bool
}

// ToolErrorClass is the runtime's coarse label for a failed Tool call. It
// exists so the runtime, the event stream and later analysis can tell apart
// the failures that need different handling without parsing the message text:
// a bad argument is the model's to fix, a permission refusal is final, a
// timeout may be retried only when the caller decides it is safe.
type ToolErrorClass string

const (
	ToolErrorInvalidInput  ToolErrorClass = "invalid_input"
	ToolErrorNotFound      ToolErrorClass = "not_found"
	ToolErrorPermission    ToolErrorClass = "permission_policy"
	ToolErrorTimeout       ToolErrorClass = "timeout"
	ToolErrorTransient     ToolErrorClass = "transient"
	ToolErrorCommandFailed ToolErrorClass = "command_failed"
	ToolErrorInternal      ToolErrorClass = "internal"
)

// ClassifyToolError maps a failed call's message onto the error-class
// vocabulary. Refusals and timeouts are matched before validation and generic
// failures: a wrong guess between internal and command_failed costs little,
// while turning a refusal into "try again" costs a loop.
func ClassifyToolError(message string) ToolErrorClass {
	text := strings.ToLower(strings.TrimSpace(message))
	switch {
	case text == "":
		return ToolErrorInternal
	case strings.Contains(text, "permission") || strings.Contains(text, "not allowed") ||
		strings.Contains(text, "denied") || strings.Contains(text, "policy refused") ||
		strings.Contains(text, "step refused") || strings.Contains(text, "escapes workspace") ||
		strings.Contains(text, "outside what this tool can read"):
		return ToolErrorPermission
	case strings.Contains(text, "approval timeout") || strings.Contains(text, "timed out") ||
		strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded"):
		return ToolErrorTimeout
	case strings.Contains(text, "unexpected parameter") || strings.Contains(text, "is required") ||
		strings.Contains(text, "must be a") || strings.Contains(text, "must be one of") ||
		strings.Contains(text, "invalid parameter") || strings.Contains(text, "is not defined") ||
		strings.Contains(text, "script error"):
		return ToolErrorInvalidInput
	case strings.Contains(text, "not found") || strings.Contains(text, "no such file") ||
		strings.Contains(text, "does not exist") || strings.Contains(text, "is a directory"):
		return ToolErrorNotFound
	case strings.Contains(text, "exited with code") || strings.Contains(text, "exit code") ||
		strings.Contains(text, "exit status"):
		return ToolErrorCommandFailed
	case strings.Contains(text, "temporarily unavailable") || strings.Contains(text, "connection reset") ||
		strings.Contains(text, "connection refused") || strings.Contains(text, "rate limit") ||
		strings.Contains(text, "too many requests") || strings.Contains(text, "service unavailable"):
		return ToolErrorTransient
	default:
		return ToolErrorInternal
	}
}

// ToolResult represents the result of a tool execution
type ToolResult struct {
	Success bool   `json:"success"`
	Content string `json:"content"`
	// LogContent is the full text recorded in session events when Content had
	// to be shortened for the model.
	LogContent string         `json:"log_content,omitempty"`
	Error      string         `json:"error,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	// Media holds stored references to media returned alongside the text (for
	// example screenshots from a browser tool). Entries must be stored media
	// references, never inline base64: results are serialized into task records,
	// checkpoints and session events.
	Media []MediaAttachment `json:"media,omitempty"`
	// ErrorClass labels a failed call for the runtime and the event stream.
	// Producers may leave it empty; the executor fills it in at the single
	// boundary every tool call passes through.
	ErrorClass ToolErrorClass `json:"error_class,omitempty"`
	// Retryable reports that repeating the identical call may succeed without
	// the model changing anything. Set only for transient failures; a schema
	// violation or a refusal is never retryable.
	Retryable bool `json:"retryable,omitempty"`
	// Next is an orchestration route the Tool wants the runtime to follow.
	// Execution gates use wait_tool / wait_approval; a mid-execution pause
	// for user input is expressed through PendingInput instead, because the
	// session lifecycle is a runtime decision rather than a route action.
	Next            *Route                `json:"next,omitempty"`
	PendingApproval *AgentPendingApproval `json:"pending_approval,omitempty"`
	PendingInput    *AgentPendingInput    `json:"pending_input,omitempty"`
	WorkspaceOps    []WorkspaceOperation  `json:"workspace_ops,omitempty"`
	RecordRefs      []string              `json:"record_refs,omitempty"`
	// Refused marks a call a policy declined without the runtime failing: no
	// answer exists for it, so a program that reaches one skips the step
	// instead of dying on it. It is still a refusal — a caller must not treat
	// the result as a success or retry the same call unchanged.
	Refused bool `json:"refused,omitempty"`
}

// JSONSchema represents a JSON Schema for tool parameters
type JSONSchema struct {
	Name        string                  `json:"name,omitempty"`
	Description string                  `json:"description,omitempty"`
	Type        string                  `json:"type"`
	Properties  map[string]JSONProperty `json:"properties,omitempty"`
	Required    []string                `json:"required,omitempty"`
}

type JSONProperty struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}
