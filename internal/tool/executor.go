package tool

import (
	"context"
	"fmt"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// DefaultToolTimeout bounds every builtin tool call that arrives without a
// deadline.
//
// A tool that never returns never lets its AgentTurn finish, so no
// completion/failure event is written and the session is left stuck in
// "running" forever (see ISSUE-bash-timeout-grandchild-hang,
// ISSUE-tui-no-recovery-entry-deadlock). Rather than rely on each tool to
// remember a timeout, the executor — the single entry point for every tool
// call — guarantees one. A tool with its own shorter deadline (Bash's
// timeout_ms, MCP's per-server timeout, REPL's compute budget) still fires
// first; this is the outer backstop, set wide because the engine cannot know
// how long a legitimate call takes in a given deployment.
const DefaultToolTimeout = 60 * time.Minute

// MCPToolDispatcher is the slice of the MCP adapter the executor needs.
//
// The executor names the behaviour rather than importing the mcp package so
// the tool layer keeps no opinion about transport, handshake or discovery —
// it only needs to know that some tool names are served elsewhere.
type MCPToolDispatcher interface {
	HasTool(name string) bool
	CallTool(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error)
}

type ToolExecutor struct {
	registry *ToolRegistry
	mcp      MCPToolDispatcher
}

func NewToolExecutor(registry *ToolRegistry) *ToolExecutor {
	return &ToolExecutor{registry: registry}
}

// SetMCPDispatcher routes tool names served by an MCP server to that server
// instead of the builtin registry.
//
// MCP tools are not registered in the registry because they do not exist until
// a server is connected: their names come from tools/list at startup, and a
// name in the registry would have to be kept in sync with a live connection
// that can come and go. Dispatching by lookup keeps one owner per tool name.
func (e *ToolExecutor) SetMCPDispatcher(dispatcher MCPToolDispatcher) {
	e.mcp = dispatcher
}

// MCPExecutor exposes the dispatcher so callers that need to execute an MCP
// tool directly (outside a TurnLoop) can do so without guessing whether one is
// configured.
func (e *ToolExecutor) MCPExecutor() MCPToolDispatcher {
	if e == nil {
		return nil
	}
	return e.mcp
}

func (e *ToolExecutor) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	if e == nil {
		return &types.ToolResult{Success: false, Error: "tool registry is not configured"}, nil
	}
	if e.mcp != nil && e.mcp.HasTool(name) {
		// Deliberately not validated against a Parameters() schema: the
		// engine's schema type is a lossy projection of the server's JSON
		// Schema, and rejecting a correct call because a nested object was
		// flattened to "object" would break tools that work fine. The server
		// validates its own arguments.
		result, err := e.mcp.CallTool(ctx, name, args)
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		if result == nil {
			result = &types.ToolResult{Success: false, Error: "tool returned nil result"}
		}
		applyResultClassification(result)
		appendTruncationNotice(result)
		return result, nil
	}
	if e.registry == nil {
		return &types.ToolResult{Success: false, Error: "tool registry is not configured"}, nil
	}
	t, err := e.registry.Lookup(name)
	if err != nil {
		return &types.ToolResult{
			Success:    false,
			Error:      err.Error(),
			ErrorClass: types.ToolErrorInvalidInput,
		}, nil
	}
	normalized, err := NormalizeParameters(t.Parameters(), args)
	if err != nil {
		return &types.ToolResult{
			Success:    false,
			Error:      err.Error(),
			ErrorClass: types.ToolErrorInvalidInput,
		}, nil
	}
	args = normalized

	// Guarantee a deadline so a hung tool cannot strand the AgentTurn. A tool
	// with its own (shorter) timeout still fires first; ctx without a deadline
	// is the only case corrected here.
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultToolTimeout)
		defer cancel()
	}

	result, err := t.Execute(ctx, args)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return &types.ToolResult{
				Success:    false,
				Error:      fmt.Sprintf("tool %q timed out after %s", name, DefaultToolTimeout),
				ErrorClass: types.ToolErrorTimeout,
			}, nil
		}
		result = &types.ToolResult{
			Success: false,
			Error:   err.Error(),
		}
	}
	if result == nil {
		result = &types.ToolResult{Success: false, Error: "tool returned nil result"}
	}
	// A tool that returns a result rather than an error can still have hit the
	// backstop; surface it instead of a success that hides a timeout.
	if ctx.Err() == context.DeadlineExceeded && result.Success {
		result.Success = false
		result.Error = fmt.Sprintf("tool %q timed out after %s", name, DefaultToolTimeout)
		result.ErrorClass = types.ToolErrorTimeout
	}

	applyResultClassification(result)
	appendTruncationNotice(result)
	return result, nil
}

// ExecutionSpec exposes the optional safety classification used by the V1
// parallel-safe Tool scheduler. Unknown tools default to serial execution in
// the registry.
func (e *ToolExecutor) ExecutionSpec(name string) types.ToolExecutionSpec {
	// An MCP tool's side effects are unknowable here — it may be a read on one
	// server and a deploy on another — so it runs serially rather than being
	// batched with read-only builtins.
	if e.mcp != nil && e.mcp.HasTool(name) {
		return types.ToolExecutionSpec{Class: types.ToolSerial}
	}
	return e.registry.ExecutionSpec(name)
}

func (e *ToolExecutor) NeedsApproval(name string, _ map[string]any) (bool, error) {
	if e == nil {
		return false, fmt.Errorf("tool registry is not configured")
	}
	// MCP servers gate their own side effects; the engine has no visibility
	// into which call is dangerous, so it does not add a second gate that
	// would ask the human to approve something they cannot see.
	if e.mcp != nil && e.mcp.HasTool(name) {
		return false, nil
	}
	if e.registry == nil {
		return false, fmt.Errorf("tool registry is not configured")
	}
	t, err := e.registry.Lookup(name)
	if err != nil {
		return false, err
	}
	return t.NeedsApproval(), nil
}

func (e *ToolExecutor) ExecuteWithApproval(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	t, err := e.registry.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("tool %q not found: %w", name, err)
	}

	if t.NeedsApproval() {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("tool %q requires approval", name),
		}, nil
	}

	return e.Execute(ctx, name, args)
}

// ToolSchema returns the schema of a registered Tool, so an Agent can advertise
// a tool it never hard-coded (tools.custom). It reports false for a name the
// registry does not know, which keeps a typo from inventing an empty schema.
func (e *ToolExecutor) ToolSchema(name string) (types.JSONSchema, bool) {
	if e == nil || e.registry == nil {
		return types.JSONSchema{}, false
	}
	tool, err := e.registry.Lookup(name)
	if err != nil {
		return types.JSONSchema{}, false
	}
	return GenerateSchema(tool), true
}
