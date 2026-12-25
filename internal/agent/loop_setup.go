package agent

import (
	"context"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// WithPermissions rebuilds the tool policy from the runtime's global posture.
// The built-in floor is merged in, so this can only add restrictions.
func (t *TurnLoop) WithPermissions(posture types.PermissionsConfig, extraPhrases []string) *TurnLoop {
	t.SetPermissions(posture, extraPhrases)
	return t
}

// SetPermissions replaces the tool policy in place. Safe to call while turns
// are running: readers take the policy through currentToolPolicy (or the copy
// pinned in the turn's context), never the field directly.
func (t *TurnLoop) SetPermissions(posture types.PermissionsConfig, extraPhrases []string) {
	t.SetToolPolicy(NewPermissionPolicy(posture, extraPhrases))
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

// SetFileStore wires the workspace file store used by the Bash gate
// (bash_gate.go) to decide whether an agent has private knowledge.
//
// A setter rather than a NewTurnLoop parameter because it is build-time state
// only one caller in the tree has (internal/app, which owns the workspace
// root), and because the loop is constructed in ~30 test call sites for
// concerns that have nothing to do with knowledge. Those loops leave it nil
// and keep their previous Bash behaviour.
func (t *TurnLoop) SetFileStore(files storage.FileStore) {
	t.files = files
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
