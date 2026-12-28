package agent

import (
	"context"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// WithPermissions sets the runtime-wide permission mode and builds the tool
// policy from the global posture. Called once at startup: permission_mode is
// cold configuration, so later SetPermissions reloads keep this mode.
func (t *TurnLoop) WithPermissions(posture types.PermissionsConfig, extraPhrases []string, mode types.PermissionMode) *TurnLoop {
	t.toolPolicyMu.Lock()
	t.permissionMode = mode.Normalize()
	t.toolPolicy = NewPermissionPolicy(posture, extraPhrases, t.permissionMode)
	t.toolPolicyMu.Unlock()
	return t
}

// SetPermissions replaces the tool policy in place while keeping the permission
// mode captured at startup. Safe to call while turns are running: readers take
// the policy through currentToolPolicy (or the copy pinned in the turn's
// context), never the field directly.
func (t *TurnLoop) SetPermissions(posture types.PermissionsConfig, extraPhrases []string) {
	t.toolPolicyMu.Lock()
	policy := NewPermissionPolicy(posture, extraPhrases, t.permissionMode.Normalize())
	t.toolPolicy = policy
	t.toolPolicyMu.Unlock()
}

func (t *TurnLoop) currentToolPolicy() ToolPolicy {
	t.toolPolicyMu.RLock()
	defer t.toolPolicyMu.RUnlock()
	return t.toolPolicy
}

func NewTurnLoop(
	model types.ModelProvider,
	toolExecutor ToolExecutor,
	guardrail *GuardrailChecker,
	routeParser *RouteParser,
	hitl *HITLGate,
	hooks *HookExecutor,
	promptRenderer PromptRenderer,
) *TurnLoop {
	return &TurnLoop{
		model:          model,
		toolExecutor:   toolExecutor,
		guardrail:      guardrail,
		routeParser:    routeParser,
		hitl:           hitl,
		hooks:          hooks,
		promptRenderer: promptRenderer,
		toolPolicy:     NewDefaultToolPolicy(),
		contextPolicy:  NewDefaultContextPolicy(),
	}
}

func (t *TurnLoop) SetCheckpointStore(store types.AgentCheckpointStore) {
	t.checkpoints = store
}

// SetSessionWriter wires the optional per-layer session writer used to emit
// agent-internal events (model requests/responses, tool calls, compaction)
// into agent.jsonl. When unset, agent-level event emission is a no-op.
func (t *TurnLoop) SetSessionWriter(writer storage.SessionWriter) {
	t.sessionWriter = writer
}

func (t *TurnLoop) SetTaskRunner(runner *AsyncToolExecutor) {
	t.taskRunner = runner
}

// SetMCPTools wires the provider of MCP tool schemas.
//
// The same shape as SetFileStore and for the same reason: only internal/app has
// the live MCP connections, and the ~30 test-built loops have no use for one.
// A loop without it advertises no MCP tools, which is what it did before.
func (t *TurnLoop) SetMCPTools(provider MCPToolProvider) {
	t.mcpTools = provider
}

func (t *TurnLoop) SetToolPolicy(policy ToolPolicy) {
	if policy == nil {
		return
	}
	t.toolPolicyMu.Lock()
	t.toolPolicy = policy
	t.toolPolicyMu.Unlock()
}

func (t *TurnLoop) SetContextPolicy(policy ContextPolicy) {
	if policy != nil {
		t.contextPolicy = policy
	}
}

// emitAgentEvent appends one agent-internal event into agent.jsonl. Emission is
// a no-op when no session writer is wired or the request carries no flow
// session to write into. All events share the call/turn identity fields so
// they can be correlated back to the team/flow layers.

// toolPolicyContextKey carries the ToolPolicy a turn pinned at its start.
type toolPolicyContextKey struct{}

// withToolPolicy pins policy for the calls under ctx.
func withToolPolicy(ctx context.Context, policy ToolPolicy) context.Context {
	if policy == nil {
		return ctx
	}
	return context.WithValue(ctx, toolPolicyContextKey{}, policy)
}

// toolPolicyFor returns the policy pinned for this turn when there is one, and
// the loop's current policy otherwise (a direct toolDecision call in tests, or a
// call path that did not enter through Run).
func (t *TurnLoop) toolPolicyFor(ctx context.Context) ToolPolicy {
	if ctx != nil {
		if policy, ok := ctx.Value(toolPolicyContextKey{}).(ToolPolicy); ok && policy != nil {
			return policy
		}
	}
	return t.currentToolPolicy()
}
