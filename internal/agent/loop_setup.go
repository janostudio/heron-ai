package agent

import (
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (t *TurnLoop) WithPermissions(posture types.PermissionsConfig, extraPhrases []string) *TurnLoop {
	t.toolPolicy = NewPermissionPolicy(posture, extraPhrases)
	return t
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
	if policy != nil {
		t.toolPolicy = policy
	}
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
