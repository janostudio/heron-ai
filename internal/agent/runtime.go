package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/tool/script"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// AgentRunner executes one V1 Agent Call. TeamRuntime owns routing
// and record publication; this package only runs the model/tool loop.
type AgentRunner interface {
	Run(ctx context.Context, agent types.AgentConfig, req types.AgentRequest) (*types.AgentResult, error)
}

// TurnLoop implements one AgentTurn with a bounded Model/Tool loop.
type TurnLoop struct {
	model          types.ModelProvider
	toolExecutor   ToolExecutor
	guardrail      *GuardrailChecker
	routeParser    *RouteParser
	hitl           *HITLGate
	hooks          *HookExecutor
	promptRenderer PromptRenderer
	checkpoints    types.AgentCheckpointStore
	// transcripts is the per-session conversation this Agent continues across
	// turns. Optional: without it every turn rebuilds from recorded events.
	transcripts   types.AgentTranscriptStore
	taskRunner    *AsyncToolExecutor
	toolPolicy    ToolPolicy
	contextPolicy ContextPolicy
	sessionWriter storage.SessionWriter
	// files is the workspace file store the knowledge trees live in. It is
	// needed by the Bash gate (bash_gate.go), which asks whether the agent has
	// a private knowledge tree before letting it run a shell. Optional: a
	// TurnLoop without it grants Bash as before, which keeps every test that
	// builds a loop for an unrelated concern compiling and behaving.
	files storage.FileStore
	// mcpTools supplies schemas for the tools the MCP adapter discovered at
	// startup. Optional: without it an Agent's tools.mcp list yields no schema,
	// which is the behaviour the engine has always had, so every test that
	// builds a loop for an unrelated concern stays unaffected.
	mcpTools MCPToolProvider
	// scriptDescriber renders the Script tool's `code` description, catalog
	// included. It takes the agent's tool whitelist because the catalog must
	// match what the agent may actually call. Optional: without it the Script
	// tool never appears in a schema, which keeps the feature off by default.
	scriptDescriber func(names []string) string
}

// ModelContextSizer is an optional provider capability. The Agent package
// keeps the base ModelProvider contract small, while providers that know the
// selected model's input capacity can expose it for ContextManager.
type ModelContextSizer interface {
	MaxInputTokens(config types.ModelConfig) int
}

// ToolExecutor is kept small so the agent package does not depend on the
// concrete tool registry.
type ToolExecutor interface {
	Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error)
}

type ApprovalAwareToolExecutor interface {
	NeedsApproval(name string, args map[string]any) (bool, error)
}

// PromptRenderer renders one Agent prompt.
type PromptRenderer interface {
	Render(agent types.AgentConfig, req types.AgentRequest, rctx RenderContext) ([]types.Message, error)
}

// MCPToolProvider supplies the schemas of tools discovered at runtime from MCP
// servers.
//
// The agent package names the behaviour rather than importing the mcp package:
// it needs the schemas, not the connections, and keeping the dependency
// one-directional means the TurnLoop can be built (and tested) with a stub
// provider and no MCP server anywhere in the process.
//
// Names may be tool names or server names; a server name expands to every tool
// that server exposes.
type MCPToolProvider interface {
	ToolSchemas(names []string) []types.JSONSchema
}

// ToolSchemaProvider exposes the schema of an executable Tool. custom tools are
// registered in the tool registry but have no entry in builtinSchemas, so
// without this the config field `tools.custom` was accepted and then silently
// ignored: the executor could run the tool, the model was never told it exists.
type ToolSchemaProvider interface {
	ToolSchema(name string) (types.JSONSchema, bool)
}

// RenderContext holds the collaboration context visible to an Agent.
type RenderContext struct {
	Variables     map[string]string
	ContextBlocks []types.ContextBlock
}

// WithPermissions rebuilds the tool policy from the runtime's global posture. The
// built-in floor is merged in, so this can only add restrictions.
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
func (t *TurnLoop) emitAgentEvent(ctx context.Context, req types.AgentRequest, round int, eventType string, payload map[string]any) {
	if t == nil || t.sessionWriter == nil || strings.TrimSpace(req.FlowSessionID) == "" {
		return
	}
	// An inner tool call is still a tool call, and it belongs to the script that
	// issued it. Tagging here rather than at each emit site keeps the eight call
	// sites from drifting: a new tool event gets the fields for free.
	payload = tagScriptEvent(ctx, payload)
	payload = tagSpanEvent(req, round, eventType, payload)
	// A failed tool call is the single most common cause of "the turn did
	// something wrong" reports, and the event stream already records it. The
	// process log needs it too: an operator reads the log first, and finding
	// nothing there sends them into the session jsonl to search by timestamp.
	if eventType == types.EventToolCallFailed {
		fields := map[string]any{
			"flow_session_id": req.FlowSessionID,
			"flow_turn_id":    req.FlowTurnID,
			"team_id":         req.TeamID,
			"call_id":         req.CallID,
			"span_id":         payload["span_id"],
			"tool_name":       payload["tool_name"],
			"tool_call_id":    payload["tool_call_id"],
			"error":           payload["error"],
		}
		if class, ok := payload["error_class"]; ok {
			fields["error_class"] = class
		}
		if retryable, ok := payload["retryable"]; ok {
			fields["retryable"] = retryable
		}
		logging.Warn("tool call failed", fields)
	}
	event := storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: req.FlowSessionID,
			// FlowTurnID is what lets a consumer scope events to one turn.
			// Without it the agent layer cannot be filtered, and a listener
			// that only wants the current turn has to drop every tool event.
			FlowTurnID: req.FlowTurnID,
			TeamID:     req.TeamID,
			TeamTurnID: req.TeamTurnID,
			CallID:     req.CallID,
			CallTurnID: req.CallTurnID,
			CallType:   types.CallAgent,
			Attempt:    req.Attempt,
			RecoveryOf: req.RecoveryOf,
		},
		Payload: payload,
	}
	_, _ = t.sessionWriter.Append(ctx, req.FlowSessionID, storage.LayerAgent, event)
}

// Run executes one AgentTurn. An Agent is request/response in V1:
// multiple model/tool rounds are still internal to this one call and no
// background mailbox or active-agent protocol is introduced.
func (t *TurnLoop) Run(ctx context.Context, agent types.AgentConfig, req types.AgentRequest) (result *types.AgentResult, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Expose this turn's Agent/request to Tool implementations (Spawn) without
	// widening the Tool interface. The value is inert for every other tool.
	ctx = withSpawnIdentity(ctx, agent, req)
	var requestStats []types.ModelRequestStats
	var approvalDecision *types.HITLResponse
	defer func() {
		if result != nil {
			result.Requests = append(result.Requests, requestStats...)
			if approvalDecision != nil {
				decision := *approvalDecision
				result.Approval = &decision
			}
		}
		// A checkpoint is a resume point while a turn is waiting or
		// interrupted. Once the turn reaches a terminal status nothing will
		// resume it, so keeping the full message list only grows the disk.
		if t.checkpoints != nil && result != nil && isTerminalTurnStatus(result.Status) {
			_ = t.checkpoints.Delete(context.Background(), newCheckpointID(req))
		}
	}()
	if t.model == nil {
		return nil, fmt.Errorf("model provider is nil")
	}
	if t.promptRenderer == nil {
		return nil, fmt.Errorf("prompt renderer is nil")
	}
	if t.routeParser == nil {
		t.routeParser = NewRouteParser()
	}

	// Hooks declared in agent config are per-agent, while t.hooks is the
	// loop-wide executor, so they are merged into a per-turn executor that
	// the hook helpers below pick up from ctx. A misdeclared hook is a
	// configuration error and fails the turn up front rather than running
	// the turn without the guard the author asked for.
	turnHooks, err := t.hooks.WithCommandHooks(agent.Hooks, nil)
	if err != nil {
		return nil, err
	}
	ctx = WithHookExecutor(ctx, turnHooks)

	// 这里不再给整轮加墙钟上限。agent 的耗时由任务决定，不是函数调用的固定成本；
	// 墙钟区分不了"还在干活"和"卡住"，而且到点会把整轮已产出的结果一起丢掉。
	// 挂死由更近的守卫兜住：模型连接（internal/model/client.go 的传输超时）、
	// 单次工具（DefaultToolTimeout）、无进展（noProgressRounds / 重复读 / 同参数
	// 工具 / 同文回复）。需要上限的调用方在 call 层显式配 timeout。

	lastRound := 0
	if turnHooks != nil {
		defer func() {
			payload := hookPayload(agent, req, lastRound, nil, nil)
			if err != nil {
				payload.Error = err.Error()
			} else if result != nil {
				payload.Error = result.Error
			}
			// Background, not ctx: on_end must still run when the turn's
			// context is already done. The executor is carried explicitly.
			_ = turnHooks.Execute(WithHookExecutor(context.Background(), turnHooks), HookOnEnd, payload)
		}()
		if hookErr := turnHooks.Execute(ctx, HookOnStart, hookPayload(agent, req, 0, nil, nil)); hookErr != nil {
			t.emitErrorHook(ctx, agent, req, 0, hookErr)
			return &types.AgentResult{Status: types.TurnFailed, Reply: hookErr.Error(), Error: hookErr.Error(), Next: &types.Route{Action: types.NextFail, Reason: hookErr.Error()}}, nil
		}
	}

	// loop.max_rounds is the single round ceiling; runtime.max_agent_rounds is
	// only the default for a definition that does not set one.
	maxRounds := agent.Loop.MaxRounds
	if maxRounds <= 0 {
		maxRounds = req.MaxAgentRounds
	}
	if maxRounds <= 0 {
		maxRounds = 200
	}
	stuck := agent.Loop.Stuck.WithDefaults()
	// Bash is withheld from an agent that has private knowledge (bash_gate.go).
	// Resolved once here, at the top of the turn, and then used by BOTH
	// enforcement points: the schema list below (so the model is never told
	// about the tool) and the policy layer (so a call that arrives anyway is
	// refused). Computed once because the answer is a directory walk, not a
	// per-token cost, and because two independent computations could disagree
	// within one turn if the tree changed mid-turn.
	withheldTools, gateErr := t.withheldTools(ctx, agent, req)
	if gateErr != nil {
		t.emitErrorHook(ctx, agent, req, 0, gateErr)
		return nil, gateErr
	}
	toolSchemas := t.buildToolSchemasFiltered(ctx, agent, withheldTools)
	var compactor Compactor
	if strings.EqualFold(agent.Context.Compactor, "mechanical") {
		compactor = mechanicalCompactor{}
	} else {
		compactor = NewLLMCompactor(t.model, agent.Model)
	}
	// Conditional rules are matched where the paths exist: as this turn's tools
	// touch them. Resident rules arrived with the system prompt; these are held
	// here and injected when they apply, so a directory contract costs nothing on
	// a turn that never goes near that directory.
	ruleNotes := newRuleNoteSet(req.ConditionalRules)
	contextManager := NewContextManagerWithCompactor(t.contextConfig(agent), nil, compactor)
	contextManager.SetToolSchemas(toolSchemas)
	contextManager.SetCompactHook(func(summary string, droppedCount int) {
		t.emitAgentEvent(ctx, req, lastRound, types.EventContextCompacted, map[string]any{
			"summary":       summary,
			"dropped_count": droppedCount,
		})
	})
	if req.ResumeCheckpointID != "" && t.checkpoints == nil {
		return nil, fmt.Errorf("agent checkpoint store is not configured")
	}
	budget, err := newBudgetTracker(agent.Budget, time.Now().UTC())
	if err != nil {
		t.emitErrorHook(ctx, agent, req, 0, err)
		return nil, err
	}

	var messages []types.Message
	inputText := contextBlockText(req.ContextBlocks, "input")
	var (
		transcript *types.AgentTranscript
		promptBase []types.Message
	)
	if req.ResumeCheckpointID == "" {
		contextBlocks := t.contextPolicy.Build(req)
		if validateErr := ValidateContextBlocks(contextBlocks); validateErr != nil {
			t.emitErrorHook(ctx, agent, req, 0, validateErr)
			return nil, fmt.Errorf("context blocks: %w", validateErr)
		}
		rendered, renderErr := t.promptRenderer.Render(agent, req, RenderContext{
			Variables:     req.Variables,
			ContextBlocks: contextBlocks,
		})
		promptBase = rendered
		if renderErr != nil {
			t.emitErrorHook(ctx, agent, req, 0, renderErr)
			return nil, fmt.Errorf("render prompt: %w", renderErr)
		}
		// Continue this Agent's conversation when one exists. The rendered
		// prompt is the turn's own input, not a replacement for history: it is
		// appended to what the Agent already said and heard in this session.
		messages, transcript = t.continueTranscript(ctx, req, rendered)
		if transcript == nil {
			// No conversation to continue (first turn, or the Agent definition
			// changed). Fall back to replaying this turn's recorded events so a
			// retried turn does not start from a blank transcript.
			messages = t.replayAgentContext(ctx, req, messages)
		}
	}

	// The conversation is written when the turn ends, whatever its outcome: a
	// failed turn's partial reasoning is still what the next turn continues
	// from, and losing it would hand the model a stale history.
	if t.transcripts != nil {
		defer func() {
			t.saveTranscript(context.Background(), req, contextManager.Messages(), transcript, promptBase)
		}()
	}

	totalUsage := types.TokenUsage{}
	var lastText string
	var workspaceOps []types.WorkspaceOperation
	toolCalls := 0
	startRound := 0
	observedCompactions := 0
	usedTools := make(map[string]bool)
	successfulTools := make(map[string]bool)
	lastToolSignature := ""
	sameToolCalls := 0
	noProgressRounds := 0
	lastModelText := ""
	sameModelTexts := 0
	structuredRetries := 0
	structuredRetryTotal := 0
	emptyResponseRetries := 0
	// Repeats of one read-only call. Identical arguments return identical
	// bytes, so the newest result replaces the older ones (token cost) and the
	// count feeds the stuck guard (loop cost). Both are per turn: a resumed
	// turn rebuilds them from what it reads next.
	repeatReads := make(map[string]int)
	repeatAtWriteGen := make(map[string]int)
	latestReadResult := make(map[string]string)
	// softenedReads marks the signatures already given their one warning. The
	// first trip over the cap asks the model to move on; a second trip stops the
	// turn. Counted per turn like the streak itself.
	softenedReads := make(map[string]bool)
	repeatedReads := 0
	// Consecutive failures of the same tool with the same error class. Variants
	// of one failing action (another path, another loop variable) share the
	// class, so this catches "the same wall, another angle" rather than exact
	// repeats. A success of the tool or a workspace write starts the streak
	// over: both mean the loop made progress.
	failureStreaks := make(map[string]int)
	softenedFailures := make(map[string]bool)
	sameFailureRepeats := 0
	// Generation counter for workspace writes. A read result carries its own
	// read operation, so counting every operation would reset the streak on the
	// read itself; only a write means the earlier answer is stale.
	writeGeneration := 0
	if req.ResumeCheckpointID != "" {
		checkpoint, loadErr := t.checkpoints.Load(ctx, req.ResumeCheckpointID)
		if loadErr != nil {
			t.emitErrorHook(ctx, agent, req, 0, loadErr)
			return nil, loadErr
		}
		if checkpoint.AgentID != "" && req.AgentID != "" && checkpoint.AgentID != req.AgentID {
			return nil, fmt.Errorf("checkpoint %q belongs to Agent %q", checkpoint.ID, checkpoint.AgentID)
		}
		if compatibilityErr := validateCheckpointCompatibility(checkpoint, agent, contextManager); compatibilityErr != nil {
			return nil, compatibilityErr
		}
		// The rules an earlier attempt of this turn already triggered must not
		// arrive twice on resume. The checkpoint carries the operations that
		// triggered them, which is enough to replay the identity.
		ruleNotes.seedFromOps(checkpoint.WorkspaceOps)
		if restoreErr := contextManager.RestoreActive(checkpoint.Messages); restoreErr != nil {
			t.emitErrorHook(ctx, agent, req, 0, restoreErr)
			return nil, restoreErr
		}
		budget.usage = checkpoint.BudgetUsage
		if !checkpoint.BudgetUsage.StartedAt.IsZero() {
			budget.usage.StartedAt = checkpoint.BudgetUsage.StartedAt
		}
		totalUsage = checkpoint.Usage
		lastText = checkpoint.LastText
		lastModelText = checkpoint.LastText
		workspaceOps = append([]types.WorkspaceOperation(nil), checkpoint.WorkspaceOps...)
		toolCalls = checkpoint.BudgetUsage.ToolCalls
		startRound = checkpoint.NextRound
		lastToolSignature = checkpoint.LoopState.LastToolSignature
		sameToolCalls = checkpoint.LoopState.SameToolCalls
		noProgressRounds = checkpoint.LoopState.NoProgressRounds
		sameModelTexts = checkpoint.LoopState.SameModelTexts
		if len(checkpoint.LoopState.FailureStreaks) > 0 {
			failureStreaks = copyIntMap(checkpoint.LoopState.FailureStreaks)
			sameFailureRepeats = maxFailureStreak(failureStreaks)
		}
		if len(checkpoint.LoopState.SoftenedFailures) > 0 {
			softenedFailures = copyBoolMap(checkpoint.LoopState.SoftenedFailures)
		}
		for _, name := range checkpoint.LoopState.UsedTools {
			usedTools[name] = true
		}
		for _, name := range checkpoint.LoopState.SuccessfulTools {
			successfulTools[name] = true
		}
		if req.ResumeApprovalID != "" {
			if checkpoint.PendingApproval == nil || checkpoint.PendingApproval.RequestID != req.ResumeApprovalID {
				return nil, fmt.Errorf("checkpoint %q is not waiting for approval %q", checkpoint.ID, req.ResumeApprovalID)
			}
			if req.ResumeApproval == nil {
				return &types.AgentResult{
					Status: types.TurnWaitingApproval,
					Reply:  checkpoint.PendingApproval.Reason,
					Next:   &types.Route{Action: types.NextWaitApproval, Reason: "approval is still pending"},
					Usage:  totalUsage, Checkpoint: checkpoint,
					PendingApproval: checkpoint.PendingApproval,
				}, nil
			}
			pending := checkpoint.PendingApproval
			decisionCopy := *req.ResumeApproval
			approvalDecision = &decisionCopy
			approvedResult := &types.ToolResult{
				Success: req.ResumeApproval.Approved,
			}
			approvalRejected := !req.ResumeApproval.Approved
			policyRejected := false
			if !req.ResumeApproval.Approved {
				approvedResult.Error = "approval denied: " + req.ResumeApproval.Reason
				// A timed-out wait is not a refusal of the action: no one said
				// no. Keeping the two classes apart lets the model tell "ask
				// again / report" from "do not retry this route".
				lowerReason := strings.ToLower(strings.TrimSpace(req.ResumeApproval.Reason))
				if lowerReason == strings.ToLower(ApprovalTimeoutReason) {
					approvedResult.ErrorClass = types.ToolErrorTimeout
				} else {
					approvedResult.ErrorClass = types.ToolErrorPermission
				}
			} else {
				decision, policyReason, policyErr := t.toolDecision(ctx, agent, req, types.ToolCall{
					ID: pending.ToolCallID, Name: pending.ToolName, Arguments: pending.Arguments,
				})
				if policyErr != nil {
					approvedResult.Error = policyErr.Error()
					approvedResult.ErrorClass = types.ClassifyToolError(policyErr.Error())
					policyRejected = true
				} else if decision == ToolDeny {
					approvedResult.Error = "approval no longer valid: " + policyReason
					approvedResult.ErrorClass = types.ToolErrorPermission
					policyRejected = true
				} else {
					// The approval path executes the same Tool the batch path
					// does, so it has to report it the same way. Emitting only
					// the result left the event stream with no record that this
					// call ever ran, which is exactly what an auditor looks for
					// after approving a side-effecting Tool.
					t.emitAgentEvent(ctx, req, startRound, types.EventToolCallStarted, map[string]any{
						"round":        startRound,
						"tool_name":    pending.ToolName,
						"tool_call_id": pending.ToolCallID,
						"arguments":    pending.Arguments,
						"approval":     "approved",
					})
					// Publish the same caller-side gate the batch path uses. Without
					// it a Script approved here runs its inner calls straight against
					// the executor: no event per call, and no policy, bash gate or
					// PreToolUse hook either — the layer an approval is supposed to
					// hand the work back to.
					execCtx := t.withScriptGate(ctx, agent, req, startRound, []types.ToolCall{{
						ID: pending.ToolCallID, Name: pending.ToolName, Arguments: pending.Arguments,
					}})
					toolResult, execErr := t.toolExecutor.Execute(execCtx, pending.ToolName, pending.Arguments)
					if execErr != nil {
						approvedResult.Error = execErr.Error()
					} else if toolResult != nil {
						approvedResult = toolResult
					} else {
						approvedResult.Error = "tool returned nil result"
					}
				}
			}
			// The outcome is reported on every branch, refusal included: a Tool
			// that was denied — by the approver or by a policy that changed while
			// the decision was pending — still produced a result the model gets,
			// and the stream has to show why nothing ran.
			if approvedResult.Success {
				fields := toolResultEventFields(approvedResult)
				fields["round"] = startRound
				fields["tool_name"] = pending.ToolName
				fields["tool_call_id"] = pending.ToolCallID
				t.emitAgentEvent(ctx, req, startRound, types.EventToolCallCompleted, fields)
			} else {
				fields := toolFailureEventFields(approvedResult, approvedResult.Error)
				fields["round"] = startRound
				fields["tool_name"] = pending.ToolName
				fields["tool_call_id"] = pending.ToolCallID
				t.emitAgentEvent(ctx, req, startRound, types.EventToolCallFailed, fields)
			}
			content := toolResultContent(approvedResult)
			if addErr := contextManager.AddMessageContext(ctx, types.Message{
				Role: "tool", ToolCallID: pending.ToolCallID, Content: content,
			}); addErr != nil {
				return nil, addErr
			}
			workspaceOps = append(workspaceOps, approvedResult.WorkspaceOps...)
			// The Tool call was charged when approval was requested. Resume
			// only adds its result/output usage, so a resumed turn does not
			// double-count the same side effect.
			budget.usage.ToolOutput += len(content)
			budget.usage.FileChanges += countFileChanges(approvedResult.WorkspaceOps)
			if approvedResult.Success {
				successfulTools[pending.ToolName] = true
			}
			if approvalRejected || policyRejected {
				// A refusal is a decision that succeeded, and the model is the one
				// that has to act on it: it can propose a different approach, ask
				// the user, or explain why the work cannot be done. Ending the turn
				// here instead left the reason in a tool result nobody read — the
				// refusal reached the transcript but never the conversation.
				logging.Info("tool approval refused", map[string]any{
					"flow_session_id": req.FlowSessionID,
					"flow_turn_id":    req.FlowTurnID,
					"call_id":         req.CallID,
					"tool_name":       pending.ToolName,
					"policy_rejected": policyRejected,
					"reason":          approvedResult.Error,
				})
			}
		}
		if req.ResumeTaskID != "" {
			if t.taskRunner == nil {
				return nil, errors.New("async Tool task runner is not configured")
			}
			if checkpoint.PendingTool == nil || checkpoint.PendingTool.TaskID != req.ResumeTaskID {
				return nil, fmt.Errorf("checkpoint %q is not waiting for task %q", checkpoint.ID, req.ResumeTaskID)
			}
			task, taskErr := t.taskRunner.Load(ctx, req.ResumeTaskID)
			if taskErr != nil {
				return nil, taskErr
			}
			if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
				result := &types.AgentResult{
					Status:     types.TurnWaitingTool,
					Reply:      fmt.Sprintf("Tool task %q is still running", task.ID),
					Next:       &types.Route{Action: types.NextWaitTool, Reason: "tool task is still running"},
					Usage:      totalUsage,
					ToolCalls:  toolCalls,
					TaskID:     task.ID,
					Checkpoint: checkpoint,
				}
				return result, nil
			}
			content := task.Error
			if task.Result != nil {
				content = toolResultContent(task.Result)
			}
			if addErr := contextManager.AddMessageContext(ctx, types.Message{
				Role: "tool", ToolCallID: checkpoint.PendingTool.ToolCallID, Content: content,
			}); addErr != nil {
				return nil, addErr
			}
			if task.Result != nil {
				workspaceOps = append(workspaceOps, task.Result.WorkspaceOps...)
			}
			if task.Status == types.ToolTaskCompleted {
				successfulTools[checkpoint.PendingTool.ToolName] = true
				t.emitToolEndHook(ctx, agent, req, startRound,
					types.ToolCall{ID: checkpoint.PendingTool.ToolCallID, Name: checkpoint.PendingTool.ToolName},
					task.Result,
				)
			}
			if task.Status != types.ToolTaskCompleted {
				err := fmt.Errorf("async Tool task %q ended with status %s: %s", task.ID, task.Status, task.Error)
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					startRound, lastText, workspaceOps, toolCalls, types.TurnFailed, err, nil,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
			}
		}
		if strings.TrimSpace(inputText) != "" {
			if addErr := contextManager.AddMessageContext(ctx, types.Message{
				Role: "user", Content: inputText, Parts: contextBlockParts(req.ContextBlocks, "input"),
			}); addErr != nil {
				t.emitErrorHook(ctx, agent, req, startRound, addErr)
				return nil, addErr
			}
		}
	} else {
		contextManager.MarkEmittedCount(len(messages))
		for _, message := range messages {
			if addErr := contextManager.AddMessageContext(ctx, message); addErr != nil {
				t.emitErrorHook(ctx, agent, req, 0, addErr)
				return nil, addErr
			}
		}
	}
	// A resumed approval/task has already appended its Tool result above. It
	// must not be reintroduced as a fresh user turn, but it does need the
	// same completion/state accounting as an ordinary Tool round.
	if req.ResumeCheckpointID != "" && t.checkpoints != nil {
		defer func() {
			if err == nil && result != nil &&
				result.Status != types.TurnWaitingInput &&
				result.Status != types.TurnWaitingTool &&
				result.Status != types.TurnWaitingApproval {
				_ = t.checkpoints.Delete(context.Background(), req.ResumeCheckpointID)
			}
		}()
	}

	// Every model call from here on belongs to this conversation. Gateways that
	// route per conversation need the id on the request: without it they either
	// spread one conversation across machines or refuse the call outright
	// ("MissingSessionID"). The turn loop is the only place that knows which
	// conversation this is, so it marks the context once, before the loop.
	ctx = types.WithModelSession(ctx, req.FlowSessionID)

	seenEvidence := make(map[string]struct{})
	// previousRequestMessages is what the provider has already received: the
	// saved context of the previous turn, then each round of this one. The
	// first request of a turn is compared against it so a prefix break across
	// turns shows up in the stats too.
	var previousRequestMessages []types.Message
	if transcript != nil && len(transcript.Messages) > 0 {
		previousRequestMessages = cloneMessages(transcript.Messages)
	}
	finalNudgeSent := false
	// How many rounds before the ceiling the model is asked to wrap up: at
	// most 10, and at most the last quarter of a smaller budget.
	finalAnswerWindow := maxRounds / 4
	if finalAnswerWindow > 10 {
		finalAnswerWindow = 10
	}
	if finalAnswerWindow < 1 {
		finalAnswerWindow = 1
	}
	for round := startRound; round < maxRounds; round++ {
		// Nothing more is owed once the turn is cancelled: stop before spending
		// another model round on work the user withdrew.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("llm chat: %w", ctxErr)
		}
		lastRound = round
		if budgetErr := budget.beforeModel(ctx); budgetErr != nil {
			t.emitErrorHook(ctx, agent, req, round, budgetErr)
			if errors.Is(budgetErr, context.Canceled) || errors.Is(budgetErr, context.DeadlineExceeded) {
				return nil, budgetErr
			}
			return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round, lastText, workspaceOps, toolCalls, types.TurnFailed, budgetErr, nil,
				loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
		}
		select {
		case <-ctx.Done():
			err := ctx.Err()
			t.emitErrorHook(ctx, agent, req, round, err)
			return nil, err
		default:
		}
		// Input that arrived while this turn was running joins the conversation
		// here — before the next decision, not after the answer. The user who
		// sends it is usually correcting a plan they can already see going wrong,
		// so making them wait for the turn to end answers a question they have
		// withdrawn. The message is a plain user turn: the model treats it like
		// any other instruction and re-plans from it.
		if req.Steering != nil {
			for _, steering := range req.Steering() {
				text := contextBlockText(steering.Blocks, "input")
				if strings.TrimSpace(text) == "" {
					continue
				}
				if addErr := contextManager.AddMessageContext(ctx, types.Message{
					Role: "user", Content: text,
				}); addErr != nil {
					return nil, addErr
				}
				logging.Info("user input injected into running turn", map[string]any{
					"flow_session_id": req.FlowSessionID,
					"flow_turn_id":    req.FlowTurnID,
					"call_id":         req.CallID,
					"round":           round,
					"message_id":      steering.MessageID,
				})
			}
		}
		// The input text is fixed for the whole execution, so it is checked
		// once, on the first round this execution runs. A resumed turn starts
		// at checkpoint.NextRound: its input is fresh user text and must be
		// checked too, which a literal `round == 0` would skip.
		if round == startRound && t.guardrail != nil {
			if guardErr := t.guardrail.CheckInput(inputText); guardErr != nil {
				logging.Warn("guardrail blocked input", map[string]any{
					"call_id":  req.CallID,
					"agent_id": req.AgentID,
					"team_id":  req.TeamID,
					"error":    guardErr.Error(),
				})
				t.emitErrorHook(ctx, agent, req, round, guardErr)
				return &types.AgentResult{Status: types.TurnFailed, Reply: guardErr.Error(), Error: guardErr.Error(), Next: &types.Route{Action: types.NextCoordinate, Reason: guardErr.Error()}}, nil
			}
		}

		// Compact before the request is assembled. AddMessage deliberately does
		// not compact on its own: it has no context to cancel the compactor
		// with, so a stalled provider could hold it past the turn deadline.
		// This is the once-per-round point where the threshold is acted on,
		// and it runs on the turn's context — a cancelled turn cancels the
		// summarisation call with it.
		if contextManager.NeedsCompaction() {
			if compactErr := contextManager.Compact(ctx); compactErr != nil {
				// Not fatal: the request below may still fit, and a provider
				// that rejects it triggers the CompactForce path, which is the
				// stronger recovery.
				logging.Warn("context compaction failed", map[string]any{
					"call_id":  req.CallID,
					"agent_id": req.AgentID,
					"round":    round,
					"error":    compactErr.Error(),
				})
			}
		}
		// Round budget is nearly spent: ask the model to wrap up once, and on
		// the last round remove tools so the reply has to be text.
		remainingRounds := maxRounds - round
		if remainingRounds <= finalAnswerWindow && !finalNudgeSent && round > startRound {
			finalNudgeSent = true
			nudge := fmt.Sprintf("已接近轮次上限（还剩 %d 轮）：停止继续检索，直接用已有证据给出最终答复，不要再调用工具。", remainingRounds)
			if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "user", Content: nudge}); addErr != nil {
				return nil, addErr
			}
			t.emitAgentEvent(ctx, req, round, types.EventAgentFeedback, map[string]any{"round": round, "content": nudge})
		}
		roundToolSchemas := toolSchemas
		if remainingRounds <= 1 && round > startRound {
			roundToolSchemas = nil
		}
		modelConfig := structuredModelConfig(agent)
		var resp *types.ChatResponse
		var chatErr error
		var callDuration time.Duration
		contextRecovered := false
		modelRetries := 0
		modelRetryWaited := time.Duration(0)
		maxRetries := agent.Loop.MaxModelRetries
		if maxRetries == 0 {
			maxRetries = 2
		}
		for {
			requestMessages := repairToolCallPairing(contextManager.Messages())
			// The note rides at the tail of the request, above nothing that has to
			// stay stable: the system prefix and the history above it are what the
			// provider caches, and neither changes when a rule triggers.
			if noteMessage, hasNotes := ruleNotes.noteMessage(); hasNotes {
				requestMessages = append(append([]types.Message(nil), requestMessages...), noteMessage)
			}
			// The context-status hint rides at the tail for the same reason: it
			// describes this request, not the conversation, so it is appended to
			// the request only and never enters the context manager.
			if statusMessage := contextStatusMessage(contextManager.UsageRatio()); statusMessage != nil {
				requestMessages = append(append([]types.Message(nil), requestMessages...), *statusMessage)
			}
			contextStats := contextManager.Stats()
			stats := buildModelRequestStats(
				round,
				requestMessages,
				roundToolSchemas,
				contextStats.EstimatedTokens,
				contextManager.CompactionCount() > observedCompactions || contextRecovered,
			)
			if len(previousRequestMessages) > 0 {
				stats.PrefixCommonMessages, stats.FirstDiffIndex = compareRequestPrefix(previousRequestMessages, requestMessages)
			}
			previousRequestMessages = requestMessages
			requestStatIndex := len(requestStats)
			requestStats = append(requestStats, stats)
			observedCompactions = contextManager.CompactionCount()

			callStarted := time.Now()
			resp, chatErr = t.model.Chat(ctx, requestMessages, roundToolSchemas, modelConfig)
			callDuration = time.Since(callStarted)
			contextManager.MarkRequestEmitted()
			// The answer may arrive after the user cancelled — a fast model can
			// finish before the cancel reaches it. Nothing from that response may
			// be recorded: the model_response event is replayed into the next
			// turn's context, so keeping it makes the cancelled question
			// resurface as the next answer.
			if ctxErr := ctx.Err(); ctxErr != nil {
				logging.Info("model response discarded after cancel", map[string]any{
					"flow_session_id": req.FlowSessionID,
					"flow_turn_id":    req.FlowTurnID,
					"call_id":         req.CallID,
					"agent_id":        req.AgentID,
					"round":           round,
				})
				return nil, fmt.Errorf("llm chat: %w", ctxErr)
			}
			requestStats[requestStatIndex].DurationMS = callDuration.Milliseconds()
			if resp != nil {
				requestStats[requestStatIndex].Usage = resp.Usage
				requestStats[requestStatIndex].FinishReason = resp.FinishReason
				if resp.Model != "" {
					requestStats[requestStatIndex].Model = resp.Model
				}
				fields := map[string]any{
					"round": round,
					"text":  resp.Text,
					// The round's own timing. Without it the largest slice of a turn
					// — the model call — is the only one a reader cannot measure:
					// start and end are both absent, so a waterfall has a hole where
					// the time actually went.
					"started_at":  callStarted.UTC(),
					"duration_ms": callDuration.Milliseconds(),
					// What the model thought before it answered. Providers
					// already parse it (reasoning_content / thinking blocks);
					// dropping it here is why a turn could show a tool call and
					// an answer with nothing in between. It is recorded, not
					// replayed: replay builds the next request from text and
					// tool calls only.
					"reasoning":     resp.Reasoning,
					"tool_calls":    resp.ToolCalls,
					"usage":         resp.Usage,
					"finish_reason": resp.FinishReason,
					"model":         resp.Model,
				}
				// A structured Agent answers with a JSON envelope. Progress
				// consumers show text to a user, so the envelope has to say
				// what it is and carry the readable field with it — otherwise
				// the raw JSON is what lands in the chat.
				if agent.Structured != nil {
					fields["structured"] = true
					if reply := structuredReply(resp.Text); reply != "" {
						fields["reply"] = reply
					}
				}
				t.emitAgentEvent(ctx, req, round, types.EventAgentModelResponse, fields)
			}
			if chatErr == nil {
				// An empty reply (no text, no tool calls) is a failed model call,
				// not a schema violation. The retry must not claim the reply was
				// invalid JSON — the model never produced any. It still has to say
				// something: a silent retry resends a byte-identical prompt, and a
				// provider that answered empty once answers empty again (measured:
				// three attempts, same 11560-token prompt, completion_tokens 1/2/2).
				if isEmptyModelResponse(resp) && !isStructuredOutputTruncated(resp.FinishReason) &&
					modelRetries < maxRetries &&
					(agent.Structured == nil || emptyResponseRetries < emptyResponseRetryBudget) {
					modelRetries++
					if agent.Structured != nil {
						emptyResponseRetries++
					}
					hint := emptyResponseRetryHint(agent.Structured)
					if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "user", Content: hint}); addErr != nil {
						return nil, addErr
					}
					t.emitAgentEvent(ctx, req, round, types.EventAgentFeedback, map[string]any{
						"round":   round,
						"content": hint,
					})
					delay := modelRetryDelay(modelRetries, nil)
					t.emitAgentEvent(ctx, req, round, types.EventAgentModelRetry, map[string]any{
						"round":     round,
						"attempt":   modelRetries,
						"delay_ms":  delay.Milliseconds(),
						"reason":    "empty_response",
						"retryable": true,
					})
					// The usage line below is reached only for replies that
					// survive this branch, so an empty reply would otherwise
					// leave no record of its prompt size or stop reason. Those
					// two numbers are what tells "the prompt got too big" apart
					// from "the provider returned nothing".
					logging.Warn("model returned empty response, retrying", map[string]any{
						"call_id":           req.CallID,
						"agent_id":          req.AgentID,
						"team_id":           req.TeamID,
						"round":             round,
						"retry":             modelRetries,
						"model":             modelConfig.Model,
						"duration_ms":       callDuration.Milliseconds(),
						"wait_ms":           delay.Milliseconds(),
						"finish_reason":     resp.FinishReason,
						"prompt_tokens":     resp.Usage.PromptTokens,
						"completion_tokens": resp.Usage.CompletionTokens,
					})
					if retryErr := sleepModelRetry(ctx, delay); retryErr != nil {
						chatErr = retryErr
						break
					}
					continue
				}
				break
			}
			if isContextLimitError(chatErr) && !contextRecovered {
				if compactErr := contextManager.CompactForce(ctx); compactErr == nil {
					contextRecovered = true
					continue
				}
			}
			// A cancelled call is not a transient failure: retrying it spends the
			// user's tokens and wall time producing an answer they already said
			// they do not want.
			if errors.Is(chatErr, context.Canceled) || ctx.Err() != nil {
				break
			}
			if maxRetries < 0 || !isRetryableModelError(chatErr) || modelRetries >= maxRetries {
				break
			}
			delay := modelRetryDelay(modelRetries+1, chatErr)
			if modelRetryWaited+delay > modelRetryWaitBudget {
				break
			}
			modelRetries++
			modelRetryWaited += delay
			fields := map[string]any{
				"flow_session_id": req.FlowSessionID,
				"flow_turn_id":    req.FlowTurnID,
				"call_id":         req.CallID,
				"agent_id":        req.AgentID,
				"team_id":         req.TeamID,
				"round":           round,
				"retry":           modelRetries,
				"model":           modelConfig.Model,
				"duration_ms":     callDuration.Milliseconds(),
				"wait_ms":         delay.Milliseconds(),
				"error":           chatErr.Error(),
			}
			addProviderErrorFields(fields, chatErr)
			fields["span_id"] = modelSpanID(req, round)
			logging.Warn("model call failed, retrying", fields)
			retryFields := map[string]any{
				"round":       round,
				"attempt":     modelRetries,
				"delay_ms":    delay.Milliseconds(),
				"reason":      "provider_error",
				"retryable":   true,
				"error":       chatErr.Error(),
				"error_class": "provider_error",
			}
			addProviderErrorFields(retryFields, chatErr)
			t.emitAgentEvent(ctx, req, round, types.EventAgentModelRetry, retryFields)
			if retryErr := sleepModelRetry(ctx, delay); retryErr != nil {
				chatErr = retryErr
				break
			}
		}
		if chatErr != nil {
			fields := map[string]any{
				"flow_session_id": req.FlowSessionID,
				"flow_turn_id":    req.FlowTurnID,
				"call_id":         req.CallID,
				"agent_id":        req.AgentID,
				"team_id":         req.TeamID,
				"round":           round,
				"model":           modelConfig.Model,
				"attempts":        modelRetries + 1,
				"duration_ms":     callDuration.Milliseconds(),
				"error":           chatErr.Error(),
			}
			addProviderErrorFields(fields, chatErr)
			fields["span_id"] = modelSpanID(req, round)
			logging.ErrorUnlessCancelled(chatErr, "model chat failed", fields)
			t.emitErrorHook(ctx, agent, req, round, chatErr)
			return nil, fmt.Errorf("llm chat: %w", chatErr)
		}
		if resp == nil {
			nilErr := fmt.Errorf("model returned nil response")
			t.emitErrorHook(ctx, agent, req, round, nilErr)
			return nil, nilErr
		}
		budget.usage.ModelRounds++
		budget.usage.InputTokens += resp.Usage.PromptTokens
		budget.usage.OutputTokens += resp.Usage.CompletionTokens + resp.Usage.ReasoningTokens
		if budgetErr := budget.checkUsage(); budgetErr != nil {
			t.emitErrorHook(ctx, agent, req, round, budgetErr)
			return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round+1, resp.Text, workspaceOps, toolCalls, types.TurnFailed, budgetErr, nil,
				loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
		}
		totalUsage.PromptTokens += resp.Usage.PromptTokens
		totalUsage.CompletionTokens += resp.Usage.CompletionTokens
		totalUsage.ReasoningTokens += resp.Usage.ReasoningTokens
		totalUsage.TotalTokens += resp.Usage.TotalTokens
		totalUsage.PromptCacheHitTokens += resp.Usage.PromptCacheHitTokens
		totalUsage.PromptCacheMissTokens += resp.Usage.PromptCacheMissTokens
		totalUsage.CacheReadInputTokens += resp.Usage.CacheReadInputTokens
		totalUsage.CacheCreationInputTokens += resp.Usage.CacheCreationInputTokens
		// Info, not debug: a round of model traffic is the unit a production
		// incident is diagnosed in (latency, retries, token burn, empty replies).
		// At debug the only record of it in a shipped deployment is nothing.
		logging.Info("model request usage", map[string]any{
			"flow_session_id":             req.FlowSessionID,
			"span_id":                     modelSpanID(req, round),
			"flow_turn_id":                req.FlowTurnID,
			"team_id":                     req.TeamID,
			"call_id":                     req.CallID,
			"agent_id":                    req.AgentID,
			"round":                       round,
			"model":                       modelConfig.Model,
			"attempt":                     modelRetries + 1,
			"duration_ms":                 callDuration.Milliseconds(),
			"finish_reason":               resp.FinishReason,
			"prompt_tokens":               resp.Usage.PromptTokens,
			"completion_tokens":           resp.Usage.CompletionTokens,
			"total_tokens":                resp.Usage.TotalTokens,
			"cache_read_input_tokens":     resp.Usage.CacheReadInputTokens,
			"cache_creation_input_tokens": resp.Usage.CacheCreationInputTokens,
			"prompt_cache_hit_tokens":     resp.Usage.PromptCacheHitTokens,
			"prompt_cache_miss_tokens":    resp.Usage.PromptCacheMissTokens,
		})
		if agent.Structured != nil && isStructuredOutputTruncated(resp.FinishReason) {
			truncatedErr := errors.New("structured output truncated: model stopped at the output token limit")
			if structuredRetries < 1 && structuredRetryTotal < structuredRetryBudget && round+1 < maxRounds {
				structuredRetries++
				structuredRetryTotal++
				if addErr := contextManager.AddMessageContext(ctx, types.Message{
					Role: "assistant", Content: resp.Text,
				}); addErr != nil {
					return nil, addErr
				}
				truncatedMsg := "The previous JSON response was truncated. Return one complete JSON object only, with every required field, and no explanation or Markdown."
				if addErr := contextManager.AddMessageContext(ctx, types.Message{
					Role:    "user",
					Content: truncatedMsg,
				}); addErr != nil {
					return nil, addErr
				}
				t.emitAgentEvent(ctx, req, round, types.EventAgentFeedback, map[string]any{
					"round":    round,
					"content":  truncatedMsg,
					"raw_text": resp.Text,
				})
				lastText = resp.Text
				continue
			}
			t.emitErrorHook(ctx, agent, req, round, truncatedErr)
			return &types.AgentResult{
				Status:       types.TurnFailed,
				Reply:        resp.Text,
				Error:        truncatedErr.Error(),
				Usage:        totalUsage,
				WorkspaceOps: workspaceOps,
				ToolCalls:    toolCalls,
				Next: &types.Route{
					Action: types.NextCoordinate,
					Reason: truncatedErr.Error(),
				},
			}, nil
		}
		// Retries are exhausted and the provider still returned nothing. Fail the
		// turn with the real reason instead of letting an empty reply flow into
		// route parsing (and, for structured agents, instead of telling the model
		// its non-existent output was invalid JSON).
		if isEmptyModelResponse(resp) {
			emptyErr := fmt.Errorf("model returned empty response after %d attempt(s): no text and no tool calls", modelRetries+1)
			logging.Error("model returned empty response", map[string]any{
				"call_id":           req.CallID,
				"agent_id":          req.AgentID,
				"team_id":           req.TeamID,
				"round":             round,
				"attempts":          modelRetries + 1,
				"model":             modelConfig.Model,
				"duration_ms":       callDuration.Milliseconds(),
				"finish_reason":     resp.FinishReason,
				"prompt_tokens":     resp.Usage.PromptTokens,
				"completion_tokens": resp.Usage.CompletionTokens,
			})
			t.emitErrorHook(ctx, agent, req, round, emptyErr)
			return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
				round+1, lastText, workspaceOps, toolCalls, types.TurnFailed, emptyErr, nil,
				loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
		}
		lastText = resp.Text
		if strings.TrimSpace(resp.Text) != "" && strings.TrimSpace(resp.Text) == strings.TrimSpace(lastModelText) {
			sameModelTexts++
		} else {
			sameModelTexts = 1
			lastModelText = resp.Text
		}

		if len(resp.ToolCalls) == 0 {
			if t.guardrail != nil {
				if guardErr := t.guardrail.CheckOutput(resp.Text); guardErr != nil {
					logging.Warn("guardrail blocked output", map[string]any{
						"call_id":  req.CallID,
						"agent_id": req.AgentID,
						"team_id":  req.TeamID,
						"round":    round,
						"error":    guardErr.Error(),
					})
					t.emitErrorHook(ctx, agent, req, round, guardErr)
					return &types.AgentResult{Status: types.TurnFailed, Reply: resp.Text, Error: guardErr.Error(), Usage: totalUsage, WorkspaceOps: workspaceOps, ToolCalls: toolCalls, Next: &types.Route{Action: types.NextCoordinate, Reason: guardErr.Error()}}, nil
				}
			}
			action, cleanText := t.routeParser.ParseWithMode(resp.Text, maxRounds > 1)
			var parsed any
			degradedStructured := false
			if agent.Structured != nil {
				parsed, err = NewStructuredOutputManager().ParseAndValidate(cleanText, agent.Structured)
				if err != nil {
					if structuredRetries < structuredOutputRetries && structuredRetryTotal < structuredRetryBudget && round+1 < maxRounds {
						structuredRetries++
						structuredRetryTotal++
						if addErr := contextManager.AddMessageContext(ctx, types.Message{
							Role: "assistant", Content: resp.Text,
						}); addErr != nil {
							return nil, addErr
						}
						invalidMsg := structuredRetryInstruction(agent.Structured)
						if addErr := contextManager.AddMessageContext(ctx, types.Message{
							Role:    "user",
							Content: invalidMsg,
						}); addErr != nil {
							return nil, addErr
						}
						t.emitAgentEvent(ctx, req, round, types.EventAgentFeedback, map[string]any{
							"round":    round,
							"content":  invalidMsg,
							"raw_text": resp.Text,
						})
						lastText = resp.Text
						continue
					}
					// Only a turn that already called a tool can complete from prose: with
					// no tool call nothing stands behind the answer, and a fabricated
					// "已转给…" must still fail. Text that starts a JSON document is
					// a broken envelope rather than prose and keeps failing the turn.
					if toolCalls > 0 && !opensJSONDocument(cleanText) {
						parsed = degradedStructuredResult(agent.Structured, cleanText)
						degradedStructured = true
						logging.Warn("structured output degraded to plain reply", map[string]any{
							"call_id":  req.CallID,
							"agent_id": req.AgentID,
							"team_id":  req.TeamID,
							"round":    round,
							"error":    err.Error(),
						})
						// The reply comes from prose now, so no error describes this turn.
						err = nil
					} else {
						t.emitErrorHook(ctx, agent, req, round, err)
						return &types.AgentResult{Status: types.TurnFailed, Reply: cleanText, Error: fmt.Sprintf("structured output: %v", err), Usage: totalUsage, WorkspaceOps: workspaceOps, ToolCalls: toolCalls, Next: &types.Route{Action: types.NextCoordinate, Reason: err.Error()}}, nil
					}
				}
			}
			structuredRetries = 0
			route := routeFromAction(action)
			if parsedRoute := routeFromParsed(parsed); parsedRoute != nil {
				route = parsedRoute
			}
			route = normalizeStructuredRoute(agent.Structured, route)
			reply := cleanText
			if parsedReply := stringFromParsed(parsed, "reply"); parsedReply != "" {
				reply = parsedReply
			} else if summary := structuredSummary(parsed); summary != "" {
				// schema 里没有 reply 字段时，cleanText 就是整段 JSON。它会被当成
				// 答复转述出去（repo-info 曾把 {"status":"done",...} 直接给到用户）。
				reply = summary
			}
			if feedback := completionFeedback(agent.Completion, agent.Structured, parsed, usedTools, successfulTools, toolCalls, workspaceOps); feedback != "" {
				if round+1 >= maxRounds {
					return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
						round+1, resp.Text, workspaceOps, toolCalls, types.TurnFailed,
						errors.New(feedback), nil, loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
				}
				if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "assistant", Content: resp.Text}); addErr != nil {
					return nil, addErr
				}
				feedbackMsg := "## Completion Feedback\n" + feedback
				if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "user", Content: feedbackMsg}); addErr != nil {
					return nil, addErr
				}
				t.emitAgentEvent(ctx, req, round, types.EventAgentFeedback, map[string]any{
					"round":   round,
					"content": feedbackMsg,
				})
				lastText = resp.Text
				continue
			}
			// A degraded round repeats the same prose the retries already saw, and it
			// ends the turn either way: the repeat is the answer, not a stall.
			if !degradedStructured && stuck.MaxSameModelTexts > 0 && sameModelTexts >= stuck.MaxSameModelTexts {
				stuck := fmt.Errorf("agent stuck: same model response repeated %d times", sameModelTexts)
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round+1, resp.Text, workspaceOps, toolCalls, types.TurnFailed, stuck, nil,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
			}
			// Record what the Agent just told the user, so the next turn in this
			// session continues the conversation instead of restarting it. Without
			// this the transcript holds only tool traffic: a follow-up like "say
			// that conclusion again" arrives with no sign the conclusion was ever
			// spoken, while "which file did you read" still works — the asymmetry
			// that made the gap hard to notice from the outside.
			//
			// The text recorded is the reply, not resp.Text: a structured turn's
			// raw output is a JSON envelope, and replaying that as history teaches
			// the model to keep answering in envelopes.
			if strings.TrimSpace(reply) != "" {
				if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "assistant", Content: reply}); addErr != nil {
					logging.Warn("agent transcript: answer not recorded", map[string]any{
						"flow_session_id": req.FlowSessionID,
						"call_id":         req.CallID,
						"error":           addErr.Error(),
					})
				}
			}
			return &types.AgentResult{Status: types.TurnCompleted, Reply: reply, Parsed: parsed, Next: route, Usage: totalUsage, WorkspaceOps: workspaceOps, ToolCalls: toolCalls}, nil
		}

		// Fill in any missing Tool call ids before they reach the transcript, the
		// events and the Tool messages. A model that omits an id used to get one
		// synthesised inside executeToolCalls (for the event pairing) while the
		// assistant message recorded an empty id, so a replay could not pair the
		// tool result back to its call and strict providers rejected the request.
		resp.ToolCalls = ensureToolCallIDs(resp.ToolCalls, round)
		toolCalls += len(resp.ToolCalls)
		budget.addTool(len(resp.ToolCalls), 0, 0)
		for _, call := range resp.ToolCalls {
			usedTools[call.Name] = true
		}
		signature := toolCallSignature(resp.ToolCalls)
		if signature == lastToolSignature {
			sameToolCalls++
		} else {
			sameToolCalls = 1
			lastToolSignature = signature
		}
		if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "assistant", Content: resp.Text, ToolCalls: resp.ToolCalls}); addErr != nil {
			t.emitErrorHook(ctx, agent, req, round, addErr)
			return nil, addErr
		}
		if asyncCall, ok := t.selectAsyncTool(agent, resp.ToolCalls); ok {
			if len(resp.ToolCalls) != 1 {
				err := errors.New("an asynchronous Tool call must be the only Tool call in a model response")
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round, resp.Text, workspaceOps, toolCalls, types.TurnFailed, err, nil), nil
			}
			if t.taskRunner == nil {
				err := errors.New("async Tool task runner is not configured")
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round, resp.Text, workspaceOps, toolCalls, types.TurnFailed, err, nil), nil
			}
			decision, reason, policyErr := t.toolDecision(ctx, agent, req, asyncCall)
			if policyErr != nil || decision == ToolDeny {
				if policyErr == nil {
					policyErr = errors.New(reason)
				}
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round, resp.Text, workspaceOps, toolCalls, types.TurnFailed, policyErr, nil,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
			}
			if decision == ToolRequireApproval {
				pending := &types.AgentPendingApproval{
					RequestID:   approvalID(req, asyncCall),
					CallID:      req.CallID,
					ToolCallID:  asyncCall.ID,
					ToolName:    asyncCall.Name,
					Arguments:   asyncCall.Arguments,
					Reason:      reason,
					RequestedAt: time.Now().UTC(),
					Channel:     "agent",
				}
				waiting := &types.AgentResult{
					Status:          types.TurnWaitingApproval,
					Reply:           reason,
					Next:            &types.Route{Action: types.NextWaitApproval, Reason: reason},
					Usage:           totalUsage,
					ToolCalls:       toolCalls,
					PendingApproval: pending,
				}
				return t.saveApprovalCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round+1, resp.Text, workspaceOps, waiting,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures))
			}
			if hookErr := t.executeHook(ctx, HookOnToolStart, hookPayload(agent, req, round, &asyncCall, nil)); hookErr != nil {
				t.emitErrorHook(ctx, agent, req, round, hookErr)
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round, resp.Text, workspaceOps, toolCalls, types.TurnFailed, hookErr, nil), nil
			}
			task := types.ToolTask{
				ID:            asyncTaskID(req, asyncCall),
				FlowSessionID: req.FlowSessionID,
				TeamID:        req.TeamID,
				TeamTurnID:    req.TeamTurnID,
				CallTurnID:    req.CallTurnID,
				AgentTurnID:   req.AgentTurnID,
				CallID:        req.CallID,
				ToolCallID:    asyncCall.ID,
				ToolName:      asyncCall.Name,
				Arguments:     asyncCall.Arguments,
			}
			if taskErr := t.taskRunner.Start(ctx, task); taskErr != nil {
				t.emitErrorHook(ctx, agent, req, round, taskErr)
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round, resp.Text, workspaceOps, toolCalls, types.TurnFailed, taskErr, nil), nil
			}
			waitResult := &types.AgentResult{
				Status:    types.TurnWaitingTool,
				Reply:     fmt.Sprintf("Tool task %q queued", task.ID),
				Next:      &types.Route{Action: types.NextWaitTool, Reason: "waiting for asynchronous Tool task"},
				Usage:     totalUsage,
				ToolCalls: toolCalls,
				TaskID:    task.ID,
			}
			checkpoint, checkpointErr := t.saveToolCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
				round+1, resp.Text, workspaceOps, &types.AgentPendingTool{
					TaskID: task.ID, ToolCallID: asyncCall.ID, ToolName: asyncCall.Name,
				})
			if checkpointErr != nil {
				return nil, checkpointErr
			}
			if checkpoint != nil {
				waitResult.Checkpoint = checkpoint
			}
			return waitResult, nil
		}
		ctx = t.withScriptGate(ctx, agent, req, round, resp.ToolCalls)
		// The paths this batch is about to touch, from the arguments. A shell
		// command reports no path, and a write that fails reports nothing at all,
		// so the arguments are the only source that covers both; the operations
		// the tools report are added afterwards for the paths they resolved.
		var touchedPaths []pathTarget
		for _, call := range resp.ToolCalls {
			touchedPaths = append(touchedPaths, callPathTargets(call)...)
		}
		results := t.executeToolCalls(ctx, agent, req, round, req.MaxParallelTools, resp.ToolCalls)
		for _, result := range results {
			if result == nil {
				continue
			}
			touchedPaths = append(touchedPaths, opPathTargets(result.WorkspaceOps)...)
		}
		for _, note := range ruleNotes.observe(touchedPaths) {
			t.emitAgentEvent(ctx, req, round, types.EventRuleInjected, map[string]any{
				"round":        round,
				"rule_id":      note.ID,
				"trigger_path": note.Path,
				"trigger_kind": note.Kind,
			})
			logging.Info("conditional rule injected", map[string]any{
				"flow_session_id": req.FlowSessionID,
				"flow_turn_id":    req.FlowTurnID,
				"call_id":         req.CallID,
				"rule_id":         note.ID,
				"trigger_path":    note.Path,
				"trigger_kind":    note.Kind,
			})
		}
		for i, call := range resp.ToolCalls {
			toolResult := results[i]
			if toolResult == nil {
				continue
			}
			failureNotice := ""
			if toolResult.Success {
				successfulTools[call.Name] = true
				resetFailureStreaks(failureStreaks, call.Name)
				resetSoftenedFailures(softenedFailures, call.Name)
				sameFailureRepeats = maxFailureStreak(failureStreaks)
			} else if toolResult.Next == nil || toolResult.Next.Action != types.NextWaitApproval {
				class := toolResult.ErrorClass
				if class == "" {
					class = types.ClassifyToolError(toolResult.Error)
				}
				key := call.Name + "\x00" + string(class)
				cap := sameFailureCap(stuck)
				failureStreaks[key]++
				if failureStreaks[key] >= cap {
					if !softenedFailures[key] {
						// First trip: warn instead of failing, like the repeated
						// read guard. A failing command can still be part of a
						// legitimate edit-and-retry loop; stopping the turn on the
						// first trip would throw away the work already done.
						softenedFailures[key] = true
						failureStreaks[key] = 0
						failureNotice = failureStreakNotice(call.Name, class, cap)
					}
				}
				sameFailureRepeats = maxFailureStreak(failureStreaks)
			}
			content := toolResultContent(toolResult)
			if toolResult.Next != nil && toolResult.Next.Action == types.NextWaitApproval {
				continue
			}
			if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "tool", ToolCallID: call.ID, Content: content}); addErr != nil {
				t.emitErrorHook(ctx, agent, req, round, addErr)
				return nil, addErr
			}
			if failureNotice != "" {
				if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "user", Content: failureNotice}); addErr != nil {
					t.emitErrorHook(ctx, agent, req, round, addErr)
					return nil, addErr
				}
			}
			if signature := readCallSignature(call); signature != "" {
				if repeatAtWriteGen[signature] != writeGeneration {
					// A write landed since this read last ran: edit-and-verify,
					// not a stall, so the streak starts over.
					repeatReads[signature] = 0
				}
				repeatReads[signature]++
				repeatAtWriteGen[signature] = writeGeneration
				if readCap := repeatedReadCap(stuck); repeatReads[signature] >= readCap && !softenedReads[signature] {
					// First trip: warn instead of failing. A read-only task has
					// no write to reset the streak, so the cap alone cannot tell
					// "the model forgot after a compaction" from "the model is
					// looping" — and a failed turn throws away everything already
					// found. The second trip happens with the warning in context,
					// which is a real stall.
					softenedReads[signature] = true
					repeatReads[signature] = 0
					repeatedReads = 0
					for _, count := range repeatReads {
						if count > repeatedReads {
							repeatedReads = count
						}
					}
					if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "user", Content: repeatedReadNotice(call, readCap)}); addErr != nil {
						t.emitErrorHook(ctx, agent, req, round, addErr)
						return nil, addErr
					}
				} else {
					if repeatReads[signature] > repeatedReads {
						repeatedReads = repeatReads[signature]
					}
					if previous, ok := latestReadResult[signature]; ok {
						// The same answer is already coming back later in this
						// conversation; keep one copy, not two.
						contextManager.ReplaceToolResult(previous, repeatedCallPlaceholder(call))
					}
					latestReadResult[signature] = call.ID
				}
			}
			workspaceOps = append(workspaceOps, toolResult.WorkspaceOps...)
			budget.usage.ToolOutput += len(content)
			fileChanges := countFileChanges(toolResult.WorkspaceOps)
			budget.usage.FileChanges += fileChanges
			if fileChanges > 0 {
				writeGeneration++
				failureStreaks = make(map[string]int)
				softenedFailures = make(map[string]bool)
				sameFailureRepeats = 0
			}
			if budgetErr := budget.checkUsage(); budgetErr != nil {
				t.emitErrorHook(ctx, agent, req, round, budgetErr)
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round+1, resp.Text, workspaceOps, toolCalls, types.TurnFailed, budgetErr, nil), nil
			}
		}
		/* Every result of this batch is in the conversation now. That makes this
		 * the one place where the turn can be picked up later without re-running
		 * anything: a process that stops here leaves a checkpoint whose messages
		 * already hold what the tools said. Without it the only recovery points
		 * were the waiting states, so a stop in the middle of ordinary tool work
		 * had nothing to resume from. */
		if checkpoint, cpErr := t.saveCheckpoint(ctx, agent, req, contextManager, budget,
			totalUsage, round+1, resp.Text, workspaceOps, nil, types.TurnRunning); cpErr == nil && checkpoint != nil {
			t.emitAgentEvent(ctx, req, round, types.EventAgentTurnProgress, map[string]any{
				"round":         round,
				"checkpoint_id": checkpoint.ID,
			})
		}
		// Progress means new evidence: a write, or a successful result whose
		// content has not been seen before in this turn. A tool that keeps
		// succeeding with the same bytes is not progress.
		progress := false
		for _, toolResult := range results {
			if toolResult == nil {
				continue
			}
			for _, op := range toolResult.WorkspaceOps {
				if op.Kind != "read" {
					progress = true
				}
			}
			if !toolResult.Success {
				continue
			}
			if key := toolResultEvidenceKey(toolResult); key != "" {
				if _, seen := seenEvidence[key]; !seen {
					seenEvidence[key] = struct{}{}
					progress = true
				}
			}
		}
		if progress {
			noProgressRounds = 0
		} else {
			noProgressRounds++
		}
		for _, toolResult := range results {
			if toolResult == nil {
				continue
			}
			if toolResult.PendingInput != nil {
				waiting := &types.AgentResult{
					Status:       types.TurnWaitingInput,
					Reply:        toolResultContent(toolResult),
					Next:         toolResult.Next,
					Usage:        totalUsage,
					WorkspaceOps: workspaceOps,
					ToolCalls:    toolCalls,
					PendingInput: toolResult.PendingInput,
				}
				return t.saveWaitingCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round+1, lastText, workspaceOps, toolCalls, waiting,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures))
			}
			if toolResult.Next == nil || toolResult.Next.Action == types.NextProceed {
				continue
			}
			agentResult := &types.AgentResult{
				Status:          statusForRoute(toolResult.Next),
				Reply:           toolResultContent(toolResult),
				Next:            toolResult.Next,
				Usage:           totalUsage,
				WorkspaceOps:    workspaceOps,
				ToolCalls:       toolCalls,
				PendingApproval: toolResult.PendingApproval,
			}
			if toolResult.Next.Action == types.NextWaitApproval {
				return t.saveApprovalCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round+1, lastText, workspaceOps, agentResult,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures))
			}
			return agentResult, nil
		}
		if stuckReason := stuckReason(stuck, sameToolCalls, noProgressRounds, sameModelTexts, repeatedReads, sameFailureRepeats); stuckReason != "" {
			if stuck.Action == "ask_user" {
				waiting := &types.AgentResult{
					Status: types.TurnWaitingInput,
					Reply:  "Agent appears stuck: " + stuckReason,
					Next:   &types.Route{Action: types.NextProceed, Reason: stuckReason},
					Usage:  totalUsage, WorkspaceOps: workspaceOps, ToolCalls: toolCalls,
				}
				return t.saveWaitingCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
					round+1, lastText, workspaceOps, toolCalls, waiting,
					loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures))
			}
			return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage,
				round+1, lastText, workspaceOps, toolCalls, types.TurnFailed,
				errors.New("agent stuck: "+stuckReason), nil,
				loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)), nil
		}
	}

	// Round budget exhausted without a tool-free answer. Keep what was produced:
	// return the last text (or the last assistant text already in context, or an
	// explicit note) as a completed partial result instead of an empty failure
	// that throws the whole turn's evidence away.
	partial := strings.TrimSpace(lastText)
	if partial == "" {
		partial = lastAssistantText(contextManager.Messages())
	}
	reply := partial
	if reply == "" {
		reply = fmt.Sprintf("已达到轮次上限（%d 轮）仍未得出最终答复；本轮已调用工具 %d 次。请缩小问题范围，或提高 loop.max_rounds。", maxRounds, toolCalls)
	} else {
		reply = fmt.Sprintf("（已达到轮次上限 %d 轮，以下为已产出的内容）\n\n%s", maxRounds, reply)
	}
	if t.guardrail != nil {
		if guardErr := t.guardrail.CheckOutput(reply); guardErr != nil {
			logging.Warn("guardrail blocked output", map[string]any{
				"call_id":  req.CallID,
				"agent_id": req.AgentID,
				"team_id":  req.TeamID,
				"round":    maxRounds,
				"error":    guardErr.Error(),
			})
			t.emitErrorHook(ctx, agent, req, maxRounds, guardErr)
			return &types.AgentResult{Status: types.TurnFailed, Reply: reply, Error: guardErr.Error(), Usage: totalUsage, WorkspaceOps: workspaceOps, ToolCalls: toolCalls, Next: &types.Route{Action: types.NextCoordinate, Reason: guardErr.Error()}}, nil
		}
	}
	logging.Warn("agent loop reached the round limit; returning partial output", map[string]any{
		"call_id":    req.CallID,
		"agent_id":   req.AgentID,
		"team_id":    req.TeamID,
		"max_rounds": maxRounds,
		"tool_calls": toolCalls,
	})
	partialResult := &types.AgentResult{
		Status:       types.TurnCompleted,
		Reply:        reply,
		Next:         &types.Route{Action: types.NextProceed, Reason: "round limit reached; partial output returned"},
		Usage:        totalUsage,
		WorkspaceOps: workspaceOps,
		ToolCalls:    toolCalls,
	}
	if checkpoint, cpErr := t.saveCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, maxRounds, reply, workspaceOps, nil, types.TurnCompleted,
		loopStateSnapshot(lastToolSignature, sameToolCalls, noProgressRounds, sameModelTexts, usedTools, successfulTools, failureStreaks, softenedFailures)); cpErr == nil && checkpoint != nil {
		partialResult.Checkpoint = checkpoint
	}
	return partialResult, nil
}

func isStructuredOutputTruncated(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens":
		return true
	default:
		return false
	}
}

// isEmptyModelResponse reports a provider reply that carried neither text nor
// tool calls. Such a reply is a failed model call, not a schema violation: a
// retry must resend the same conversation, never a "your previous response was
// not valid JSON" message describing output the model never produced.
func isEmptyModelResponse(resp *types.ChatResponse) bool {
	return resp != nil && len(resp.ToolCalls) == 0 && strings.TrimSpace(resp.Text) == ""
}

// emptyResponseRetryBudget bounds empty-response corrective turns for a
// structured agent across one run. A per-round model retry limit alone lets a
// long multi-round turn retry an empty provider reply in every round; keeping
// this budget separate from structuredRetryBudget leaves schema corrections
// their own allowance while still bounding the turn.
const emptyResponseRetryBudget = 6

// emptyResponseRetryHint states what actually happened, so the retry differs
// from the attempt that failed without claiming the model emitted invalid JSON.
// Structured agents need the format restated; plain agents only need to be
// pointed back at the user's message.
func emptyResponseRetryHint(schema *types.StructuredOutput) string {
	if schema != nil {
		return emptyStructuredRetryInstruction(schema)
	}
	return "The previous response was empty (no text and no tool calls). Answer the user's last message."
}

func contextBlockText(blocks []types.ContextBlock, kind string) string {
	for _, block := range blocks {
		if block.Kind == kind {
			return block.Text
		}
	}
	return ""
}

func (t *TurnLoop) resultWithCheckpoint(
	ctx context.Context,
	agent types.AgentConfig,
	req types.AgentRequest,
	contextManager *MessageContextManager,
	budget *budgetTracker,
	usage types.TokenUsage,
	nextRound int,
	lastText string,
	workspaceOps []types.WorkspaceOperation,
	toolCalls int,
	status types.TurnStatus,
	runErr error,
	pending *types.AgentPendingInput,
	loopStates ...types.AgentLoopState,
) *types.AgentResult {
	result := &types.AgentResult{
		Status: status, Error: runErr.Error(), Reply: runErr.Error(),
		Next:         &types.Route{Action: types.NextFail, Reason: runErr.Error()},
		Usage:        usage,
		WorkspaceOps: workspaceOps, ToolCalls: toolCalls,
	}
	checkpoint, checkpointErr := t.saveCheckpoint(ctx, agent, req, contextManager, budget, usage, nextRound, lastText, workspaceOps, pending, status, loopStates...)
	if checkpointErr == nil {
		result.Checkpoint = checkpoint
	} else {
		result.Error += "; checkpoint: " + checkpointErr.Error()
	}
	return result
}

func (t *TurnLoop) saveWaitingCheckpoint(
	ctx context.Context,
	agent types.AgentConfig,
	req types.AgentRequest,
	contextManager *MessageContextManager,
	budget *budgetTracker,
	usage types.TokenUsage,
	nextRound int,
	lastText string,
	workspaceOps []types.WorkspaceOperation,
	toolCalls int,
	result *types.AgentResult,
	loopStates ...types.AgentLoopState,
) (*types.AgentResult, error) {
	pending := pendingInputFromResult(result)
	checkpoint, err := t.saveCheckpoint(ctx, agent, req, contextManager, budget, usage, nextRound, lastText, workspaceOps, pending, types.TurnWaitingInput, loopStates...)
	if err != nil {
		return nil, err
	}
	result.Status = types.TurnWaitingInput
	result.Checkpoint = checkpoint
	return result, nil
}

func (t *TurnLoop) saveApprovalCheckpoint(
	ctx context.Context,
	agent types.AgentConfig,
	req types.AgentRequest,
	contextManager *MessageContextManager,
	budget *budgetTracker,
	usage types.TokenUsage,
	nextRound int,
	lastText string,
	workspaceOps []types.WorkspaceOperation,
	result *types.AgentResult,
	loopStates ...types.AgentLoopState,
) (*types.AgentResult, error) {
	if result == nil || result.PendingApproval == nil {
		return nil, errors.New("approval checkpoint requires pending approval")
	}
	checkpoint, err := t.saveCheckpoint(
		ctx, agent, req, contextManager, budget, usage, nextRound,
		lastText, workspaceOps, nil, types.TurnWaitingApproval,
		loopStates...,
	)
	if err != nil {
		return nil, err
	}
	if checkpoint == nil {
		return nil, errors.New("approval checkpoint store is not configured")
	}
	result.PendingApproval.CheckpointID = checkpoint.ID
	checkpoint.PendingApproval = result.PendingApproval
	if err := t.checkpoints.Save(ctx, *checkpoint); err != nil {
		return nil, err
	}
	result.Status = types.TurnWaitingApproval
	result.Checkpoint = checkpoint
	return result, nil
}

func (t *TurnLoop) saveCheckpoint(
	ctx context.Context,
	agent types.AgentConfig,
	req types.AgentRequest,
	contextManager *MessageContextManager,
	budget *budgetTracker,
	usage types.TokenUsage,
	nextRound int,
	lastText string,
	workspaceOps []types.WorkspaceOperation,
	pending *types.AgentPendingInput,
	status types.TurnStatus,
	loopStates ...types.AgentLoopState,
) (*types.AgentCheckpoint, error) {
	if t.checkpoints == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	var loopState types.AgentLoopState
	if len(loopStates) > 0 {
		loopState = loopStates[0]
	}
	checkpoint := &types.AgentCheckpoint{
		Version: types.CurrentAgentCheckpointVersion, ID: newCheckpointID(req), FlowSessionID: req.FlowSessionID,
		TeamID: req.TeamID, TeamTurnID: req.TeamTurnID, CallID: req.CallID,
		AgentID: req.AgentID, AgentTurnID: req.AgentTurnID, Attempt: req.Attempt,
		RecoveryOf: req.RecoveryOf, Status: status, NextRound: nextRound,
		LastText: lastText, Messages: contextManager.Messages(), Usage: usage,
		BudgetUsage: budget.usageSnapshot(), WorkspaceOps: append([]types.WorkspaceOperation(nil), workspaceOps...),
		PendingInput: pending, LoopState: loopState, CreatedAt: now, UpdatedAt: now,
		Compatibility: checkpointCompatibility(agent, contextManager),
	}
	if err := t.checkpoints.Save(ctx, *checkpoint); err != nil {
		logging.Error("checkpoint save failed", map[string]any{
			"flow_session_id": req.FlowSessionID,
			"call_id":         req.CallID,
			"agent_id":        req.AgentID,
			"team_id":         req.TeamID,
			"checkpoint_id":   checkpoint.ID,
			"error":           err.Error(),
		})
		return nil, err
	}
	return checkpoint, nil
}

func checkpointCompatibility(agent types.AgentConfig, contextManager *MessageContextManager) types.AgentCheckpointCompatibility {
	return types.AgentCheckpointCompatibility{
		AgentConfigHash: hashJSON(struct {
			Name       string
			Body       string
			Tools      types.ToolConfig
			Skills     []string
			Rules      []string
			Loop       types.LoopConfig
			Context    types.ContextConfig
			Completion types.CompletionConfig
		}{
			Name: agent.Name, Body: agent.Body, Tools: agent.Tools,
			Skills: agent.Skills, Rules: agent.Rules, Loop: agent.Loop,
			Context: agent.Context, Completion: agent.Completion,
		}),
		ModelFingerprint: hashJSON(struct {
			Provider string
			Model    string
		}{agent.Model.Provider, agent.Model.Model}),
		ToolSchemaHash:    contextManager.ToolSchemaHash(),
		PromptVersion:     "heron-agent-prompt-v2",
		ContextPolicyHash: hashJSON(agent.Context),
	}
}

// incompatibleCheckpoint keeps the reason and the way out in one sentence. The
// mismatch itself is ordinary — upgrading the engine changes a definition, and a
// checkpoint belongs to the definition that produced it — but "Agent configuration
// is incompatible" reads like a bug, and the reader is left with no next step.
// Resuming would run the rest of a turn under a different tool set, which is the
// one thing this check exists to prevent.
func incompatibleCheckpoint(checkpointID, field string) error {
	return fmt.Errorf(
		"checkpoint %q was recorded under a different %s: the definition changed after this turn started, which an engine upgrade does. This turn cannot be resumed; start a new one",
		checkpointID, field)
}

func validateCheckpointCompatibility(
	checkpoint *types.AgentCheckpoint,
	agent types.AgentConfig,
	contextManager *MessageContextManager,
) error {
	if checkpoint == nil {
		return nil
	}
	if checkpoint.Version > types.CurrentAgentCheckpointVersion {
		return fmt.Errorf(
			"checkpoint %q uses unsupported version %d (current %d)",
			checkpoint.ID, checkpoint.Version, types.CurrentAgentCheckpointVersion,
		)
	}
	compat := checkpoint.Compatibility
	if compat.AgentConfigHash == "" && compat.ModelFingerprint == "" &&
		compat.ToolSchemaHash == "" && compat.PromptVersion == "" &&
		compat.ContextPolicyHash == "" {
		return nil
	}
	current := checkpointCompatibility(agent, contextManager)
	if compat.AgentConfigHash != "" && compat.AgentConfigHash != current.AgentConfigHash {
		return incompatibleCheckpoint(checkpoint.ID, "agent definition")
	}
	if compat.ModelFingerprint != "" && compat.ModelFingerprint != current.ModelFingerprint {
		return incompatibleCheckpoint(checkpoint.ID, "model")
	}
	if compat.ToolSchemaHash != "" && compat.ToolSchemaHash != current.ToolSchemaHash {
		return incompatibleCheckpoint(checkpoint.ID, "tool schema")
	}
	if compat.PromptVersion != "" && compat.PromptVersion != current.PromptVersion {
		return incompatibleCheckpoint(checkpoint.ID, "prompt version")
	}
	if compat.ContextPolicyHash != "" && compat.ContextPolicyHash != current.ContextPolicyHash {
		return incompatibleCheckpoint(checkpoint.ID, "context policy")
	}
	return nil
}

func (t *TurnLoop) saveToolCheckpoint(
	ctx context.Context,
	agent types.AgentConfig,
	req types.AgentRequest,
	contextManager *MessageContextManager,
	budget *budgetTracker,
	usage types.TokenUsage,
	nextRound int,
	lastText string,
	workspaceOps []types.WorkspaceOperation,
	pending *types.AgentPendingTool,
	loopStates ...types.AgentLoopState,
) (*types.AgentCheckpoint, error) {
	checkpoint, err := t.saveCheckpoint(ctx, agent, req, contextManager, budget, usage, nextRound, lastText, workspaceOps, nil, types.TurnWaitingTool, loopStates...)
	if err != nil || checkpoint == nil {
		return checkpoint, err
	}
	checkpoint.PendingTool = pending
	if err := t.checkpoints.Save(ctx, *checkpoint); err != nil {
		return nil, err
	}
	return checkpoint, nil
}

// pendingInputFromResult returns the request that suspended the turn.
//
// The structured value wins when present: the tool already built it, and
// re-deriving it from the reply text loses any field the parser does not know
// about (Fields was one such field before it was added below). The reply
// fallback still matters for two callers that have no structured value: an
// older checkpoint whose tool predates the field, and the loop guard's
// ask_user path, which asks in prose rather than through a tool.
func pendingInputFromResult(result *types.AgentResult) *types.AgentPendingInput {
	if result == nil || result.Status != types.TurnWaitingInput {
		return nil
	}
	if result.PendingInput != nil {
		return result.PendingInput
	}
	pending := &types.AgentPendingInput{Question: result.Reply}
	if strings.HasPrefix(result.Reply, "{") {
		var raw map[string]any
		if json.Unmarshal([]byte(result.Reply), &raw) == nil {
			if question, ok := raw["question"].(string); ok {
				pending.Question = question
			}
			if header, ok := raw["header"].(string); ok {
				pending.Header = header
			}
			if multi, ok := raw["multi_select"].(bool); ok {
				pending.MultiSelect = multi
			}
			if options, ok := raw["options"].([]any); ok {
				for _, item := range options {
					if value, ok := item.(string); ok {
						pending.Options = append(pending.Options, value)
					}
				}
			}
			if fields, ok := raw["fields"].([]any); ok {
				for _, item := range fields {
					field, ok := item.(map[string]any)
					if !ok {
						continue
					}
					pending.Fields = append(pending.Fields, pendingFieldFromMap(field))
				}
			}
		}
	}
	return pending
}

// pendingFieldFromMap decodes one field of a reply-embedded request. Unknown
// keys are dropped rather than rejected: this path exists to rescue input that
// was already accepted elsewhere, and refusing it would leave the turn waiting
// with no request at all.
func pendingFieldFromMap(field map[string]any) types.PendingInputField {
	decoded := types.PendingInputField{}
	if name, ok := field["name"].(string); ok {
		decoded.Name = name
	}
	if kind, ok := field["type"].(string); ok {
		decoded.Type = kind
	}
	if description, ok := field["description"].(string); ok {
		decoded.Description = description
	}
	if required, ok := field["required"].(bool); ok {
		decoded.Required = required
	}
	if fallback, ok := field["default"].(string); ok {
		decoded.Default = fallback
	}
	if options, ok := field["options"].([]any); ok {
		for _, item := range options {
			if value, ok := item.(string); ok {
				decoded.Options = append(decoded.Options, value)
			}
		}
	}
	return decoded
}

func statusForRoute(route *types.Route) types.TurnStatus {
	if route == nil {
		return types.TurnCompleted
	}
	if route.Action == types.NextWaitTool {
		return types.TurnWaitingTool
	}
	if route.Action == types.NextWaitApproval {
		return types.TurnWaitingApproval
	}
	return types.TurnCompleted
}

func (t *TurnLoop) selectAsyncTool(agent types.AgentConfig, calls []types.ToolCall) (types.ToolCall, bool) {
	if len(agent.Loop.AsyncTools) == 0 {
		return types.ToolCall{}, false
	}
	allowed := make(map[string]struct{}, len(agent.Loop.AsyncTools))
	for _, name := range agent.Loop.AsyncTools {
		allowed[name] = struct{}{}
	}
	for _, call := range calls {
		if _, ok := allowed[call.Name]; ok {
			return call, true
		}
	}
	return types.ToolCall{}, false
}

func asyncTaskID(req types.AgentRequest, call types.ToolCall) string {
	base := req.AgentTurnID
	if base == "" {
		base = req.CallID
	}
	if base == "" {
		base = "agent"
	}
	return fmt.Sprintf("%s:%s", base, call.ID)
}

func countFileChanges(operations []types.WorkspaceOperation) int {
	count := 0
	for _, operation := range operations {
		if operation.Kind == "write" {
			count++
		}
	}
	return count
}

func (t *TurnLoop) executeToolCalls(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, round, maxParallel int, calls []types.ToolCall) []*types.ToolResult {
	callable := agent.Tools.CallableBuiltin()
	allowed := make(map[string]struct{}, len(callable)+len(agent.Tools.Custom)+len(agent.Tools.MCP))
	for _, name := range callable {
		allowed[name] = struct{}{}
	}
	for _, name := range agent.Tools.Custom {
		allowed[name] = struct{}{}
	}
	for _, name := range agent.Tools.MCP {
		allowed[name] = struct{}{}
	}
	// Collect is the protocol half of Team/Spawn, not an optional capability.
	// When a background result comes back the engine writes an assistant
	// tool_call named Collect into the transcript so the protocol keeps its
	// call/result pairing; the model then copies that call in later rounds. An
	// agent allowed to hand work out but not to collect it gets every copied
	// call rejected with "tool is not allowed", cannot tell what went wrong,
	// and retries until its rounds run out (minimal two-Team fixture,
	// 2026-10-27: the entry agent produced no final reply).
	//
	// Granting it here rather than requiring every Agent definition to list it
	// keeps the two halves together: whoever can Team can Collect.
	if _, teams := allowed[TeamToolName]; teams {
		allowed["Collect"] = struct{}{}
	}
	if _, spawns := allowed["Spawn"]; spawns {
		allowed["Collect"] = struct{}{}
	}
	// A long-running MCP tool call yields a task handle that the model collects
	// with Collect; the same pairing rule applies as for Team/Spawn.
	if len(agent.Tools.MCP) > 0 {
		allowed["Collect"] = struct{}{}
	}
	filtered := make([]types.ToolCall, len(calls))
	copy(filtered, calls)
	// Why a call never reaches the executor, keyed by position in the batch.
	// This used to be encoded by blanking Name and stuffing the reason into
	// Arguments, which made the reason unreadable without reverse-engineering
	// the arguments and rewrote the call the model made: the tool_call event is
	// supposed to show the arguments as sent.
	availableNames := make([]string, 0, len(allowed))
	for name := range allowed {
		availableNames = append(availableNames, name)
	}
	sort.Strings(availableNames)
	notAllowedMsg := "tool is not allowed for this Agent; tools it can call: " + strings.Join(availableNames, ", ")
	if _, canDelegate := allowed[TeamToolName]; canDelegate {
		notAllowedMsg += "; delegate work that needs other tools with Team"
	}
	rejected := make(map[int]string, len(calls))
	for i, call := range filtered {
		if _, ok := allowed[call.Name]; !ok {
			rejected[i] = notAllowedMsg
		}
	}
	// A tool the definition moved into the sandbox is callable only from inside a
	// program. The schema no longer offers it, and this is where "not offered"
	// becomes "not accepted": every sandbox tool passes the allowlist above (that
	// is what lets a program call it), so a model that emits the name anyway would
	// otherwise be served exactly as if the surface had never been narrowed.
	for i, call := range filtered {
		if _, ok := rejected[i]; ok {
			continue
		}
		if _, _, insideProgram := script.StepFromContext(ctx); insideProgram {
			continue
		}
		if reason, sandboxOnly := sandboxOnlyReason(agent, call.Name); sandboxOnly {
			rejected[i] = reason
		}
	}
	// A model may omit the tool call id. The started/completed/failed events
	// share this value as their pairing key, so it has to exist before the
	// first event is emitted and must not change afterwards.
	for i := range filtered {
		if filtered[i].ID == "" {
			filtered[i].ID = fmt.Sprintf("tc-%d-%d", round, i)
		}
	}
	for i, call := range filtered {
		// Already refused for a reason of its own; the policy has nothing to add
		// and must not overwrite it.
		if _, ok := rejected[i]; ok {
			continue
		}
		decision, reason, policyErr := t.toolDecision(ctx, agent, req, call)
		if policyErr != nil {
			rejected[i] = policyErr.Error()
			continue
		}
		if decision == ToolDeny {
			rejected[i] = reason
			continue
		}
		if decision == ToolRequireApproval {
			return approvalResults(filtered, rejected, i, req, reason)
		}
	}
	if batch, ok := t.toolExecutor.(BatchToolExecutor); ok && parallelToolsEnabled(agent) {
		results := make([]*types.ToolResult, len(filtered))
		parallelCalls := make([]types.ToolCall, 0, len(filtered))
		parallelIndexes := make([]int, 0, len(filtered))
		for i, call := range filtered {
			if why, ok := rejected[i]; ok {
				results[i] = t.rejectToolCall(ctx, agent, req, round, calls[i], call, why)
				continue
			}
			if err := t.executeHook(ctx, HookOnToolStart, hookPayload(agent, req, round, &call, nil)); err != nil {
				t.emitErrorHook(ctx, agent, req, round, err)
				results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, err.Error())
				continue
			}
			t.emitAgentEvent(ctx, req, round, types.EventToolCallStarted, map[string]any{
				"round":        round,
				"tool_name":    call.Name,
				"tool_call_id": call.ID,
				"arguments":    call.Arguments,
			})
			parallelCalls = append(parallelCalls, call)
			parallelIndexes = append(parallelIndexes, i)
		}
		batchResults := NewToolBatchExecutor(batch, maxParallel, true).Execute(ctx, parallelCalls)
		for i, result := range batchResults {
			t.normalizePauseRequest(req, parallelCalls[i], result)
			results[parallelIndexes[i]] = result
			t.emitToolEndHook(ctx, agent, req, round, parallelCalls[i], result)
			if result != nil && result.Success {
				fields := toolResultEventFields(result)
				fields["round"] = round
				fields["tool_name"] = parallelCalls[i].Name
				fields["tool_call_id"] = parallelCalls[i].ID
				t.emitAgentEvent(ctx, req, round, types.EventToolCallCompleted, fields)
			} else {
				errMsg := "tool returned nil result"
				if result != nil && result.Error != "" {
					errMsg = result.Error
				}
				fields := toolFailureEventFields(result, errMsg)
				fields["round"] = round
				fields["tool_name"] = parallelCalls[i].Name
				fields["tool_call_id"] = parallelCalls[i].ID
				t.emitAgentEvent(ctx, req, round, types.EventToolCallFailed, fields)
			}
		}
		return results
	}

	results := make([]*types.ToolResult, len(filtered))
	for i, call := range filtered {
		if why, ok := rejected[i]; ok {
			results[i] = t.rejectToolCall(ctx, agent, req, round, calls[i], call, why)
			continue
		}
		if t.toolExecutor == nil {
			results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, "tool executor is nil")
			continue
		}
		if err := t.executeHook(ctx, HookOnToolStart, hookPayload(agent, req, round, &call, nil)); err != nil {
			t.emitErrorHook(ctx, agent, req, round, err)
			results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, err.Error())
			continue
		}
		t.emitAgentEvent(ctx, req, round, types.EventToolCallStarted, map[string]any{
			"round":        round,
			"tool_name":    call.Name,
			"tool_call_id": call.ID,
			"arguments":    call.Arguments,
		})
		result, err := t.toolExecutor.Execute(ctx, call.Name, call.Arguments)
		if err != nil {
			logging.Error("tool execution failed", map[string]any{
				"flow_session_id": req.FlowSessionID,
				"flow_turn_id":    req.FlowTurnID,
				"call_id":         req.CallID,
				"agent_id":        req.AgentID,
				"team_id":         req.TeamID,
				"round":           round,
				"span_id":         toolSpanID(req, call.ID),
				"tool_name":       call.Name,
				"error":           err.Error(),
			})
			result = &types.ToolResult{Success: false, Error: err.Error()}
		}
		if result == nil {
			result = &types.ToolResult{Success: false, Error: "tool returned nil result"}
		}
		if result.Success {
			fields := toolResultEventFields(result)
			fields["round"] = round
			fields["tool_name"] = call.Name
			fields["tool_call_id"] = call.ID
			t.emitAgentEvent(ctx, req, round, types.EventToolCallCompleted, fields)
		} else {
			fields := toolFailureEventFields(result, result.Error)
			fields["round"] = round
			fields["tool_name"] = call.Name
			fields["tool_call_id"] = call.ID
			t.emitAgentEvent(ctx, req, round, types.EventToolCallFailed, fields)
		}
		t.normalizePauseRequest(req, call, result)
		results[i] = result
		t.emitToolEndHook(ctx, agent, req, round, call, result)
	}
	return results
}

// normalizePauseRequest fills the parts of a mid-program approval that only the
// turn loop knows.
//
// Two things are added to what the sandbox produced:
//   - the request id, which is how a later resume says "this is the question I am
//     answering"; the sandbox has no agent turn id, so it cannot mint one.
//   - the resume coordinates, appended to the call arguments: the resumed turn
//     re-issues the same REPL call, and those two values are what let it skip the
//     finished steps and run exactly the approved one.
func (t *TurnLoop) normalizePauseRequest(req types.AgentRequest, call types.ToolCall, result *types.ToolResult) {
	if result == nil || result.PendingApproval == nil || result.PendingApproval.RequestID != "" {
		return
	}
	pending := result.PendingApproval
	pending.RequestID = approvalID(req, call)
	// The parked tool is the one that ran; a paused program must resume by being
	// re-issued, never by calling the step's tool with the program's arguments.
	pending.ToolName = call.Name
	pending.CallID = req.CallID
	pending.ToolCallID = call.ID
	pending.Channel = "agent"
	if pending.RequestedAt.IsZero() {
		pending.RequestedAt = time.Now().UTC()
	}
	args := make(map[string]any, len(call.Arguments)+4)
	for key, value := range call.Arguments {
		args[key] = value
	}
	if meta, ok := result.Metadata, true; ok && meta != nil {
		if id, ok := meta["script_id"].(string); ok && id != "" {
			args["resume_script_id"] = id
		}
		if step, ok := meta["step"]; ok {
			args["resume_step"] = step
		}
		// No third key: the validator rejects parameters a tool does not declare, and
		// the step's tool already travels in the approval reason.
	}
	pending.Arguments = args
	result.Next = &types.Route{Action: types.NextWaitApproval, Reason: pending.Reason}
}

func (t *TurnLoop) toolDecision(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, call types.ToolCall) (ToolDecision, string, error) {
	// The knowledge gate (bash_gate.go) is checked here, before the policy, and
	// deliberately not in executeToolCalls' allowlist.
	//
	// executeToolCalls is NOT the only path from a model's ToolCall to an
	// executed Tool. There are three, and the other two are easy to miss
	// because they do not touch the allowlist at all:
	//
	//	executeToolCalls  ~1265  the ordinary batch path
	//	the async path    ~760   selectAsyncTool -> toolDecision -> taskRunner
	//	approval resume   ~330   checkpoint.PendingApproval -> toolDecision -> Execute
	//
	// The async path dispatches through the durable task runner and the resume
	// path re-runs a call that was stored before the gate existed — a checkpoint
	// written by an older build, or by an agent whose tree gained an entry
	// between the approval being requested and granted. Putting the gate only in
	// the allowlist would leave both open, and the resume path in particular
	// would execute a Bash command that the schema layer had already stopped
	// advertising.
	//
	// toolDecision is the one place all three already consult, so gating here
	// covers the paths by construction rather than by three call sites agreeing
	// to remember.
	if decision, reason, denied := t.knowledgeGateDecision(ctx, agent, req, call); denied {
		return decision, reason, nil
	}
	decision, reason, err := t.toolPolicy.Check(ctx, ToolPolicyRequest{
		Agent: agent, Call: call, FlowID: req.FlowSessionID, TeamID: req.TeamID, CallID: req.CallID,
	})
	if err != nil {
		return decision, reason, err
	}
	if decision == ToolDeny {
		return decision, reason, nil
	}
	// A statement inside a REPL program cannot ask a question mid-run. Two answers
	// are possible, and which one applies depends on who already said yes:
	//   - the posture asks about this tool, and the human approved the program before it
	//     started → the grant covers the call and it runs;
	//   - nothing approved it — a restricted command in a Flow that otherwise allows
	//     shell, for instance → refuse here, before the effect, with a reason that
	//     names the way out. That is a decision, not a wait.
	//
	// The step marker is required, not incidental: it is the only thing that
	// distinguishes "a statement inside a program" from "the program call itself".
	if decision == ToolRequireApproval && inScript(ctx) {
		if grant := script.GrantFromContext(ctx); grant != nil {
			scriptID, step, _ := script.StepFromContext(ctx)
			if grant.CoversStep(scriptID, step) {
				grant.RecordStep()
				return ToolAllow, "approved for this step: " + reason, nil
			}
			if grant.Covers(call.Name) {
				grant.Record(call.Name)
				return ToolAllow, "approved with this " + ScriptToolName + " call: " + reason, nil
			}
		}
		// No approval covers this step. Return the ask and let the sandbox pause the
		// program there: the turn parks as waiting_approval, and the resumed run
		// replays the finished steps and executes this one under the answer.
		if agent.HITL == nil || !agent.HITL.Enabled {
			// Nothing can answer this step. It is refused instead of parked, and the
			// refusal is marked so the sandbox skips it: parking would wait for an
			// answer that does not exist, and failing the step would discard every
			// step the program already ran.
			return ToolDeny, stepRefusedPrefix + reason + " (this Agent has hitl disabled, so the step cannot be approved; running the same command again will be refused too)", nil
		}
		return ToolRequireApproval, reason, nil
	}
	// A REPL call itself is not a capability question. Whether a program may do
	// something is decided per step while it runs: the sandbox pauses at the first
	// step whose tool needs a human, and the answer covers that step only. There is
	// no upfront approval any more — it asked the human to approve a program whose
	// statements they could not see, which carried no information.
	if isScriptTool(call.Name) {
		return decision, reason, nil
	}
	if decision == ToolRequireApproval {
		if agent.HITL == nil || !agent.HITL.Enabled {
			return ToolDeny, "Tool requires approval but Agent HITL is disabled", nil
		}
		return decision, reason, nil
	}
	// An Agent can be told to stop at specific tools. This is the only switch
	// that works for a tool whose own answer is "routine": Define is routine in
	// general and consequential for one Agent, and the tool cannot tell which
	// Agent is calling it.
	if toolRequiresHumanAnswer(agent.HITL, call.Name) {
		if agent.HITL == nil || !agent.HITL.Enabled {
			return ToolDeny, fmt.Sprintf("%s is listed in hitl.require but this Agent has hitl disabled, so it cannot be approved", call.Name), nil
		}
		return ToolRequireApproval, fmt.Sprintf("%s is listed in hitl.require", call.Name), nil
	}
	if aware, ok := t.toolExecutor.(ApprovalAwareToolExecutor); ok {
		required, approvalErr := aware.NeedsApproval(call.Name, call.Arguments)
		if approvalErr != nil {
			return ToolDeny, approvalErr.Error(), nil
		}
		if required {
			if agent.HITL == nil || !agent.HITL.Enabled {
				return ToolDeny, "tool requires approval but Agent HITL is disabled", nil
			}
			return ToolRequireApproval, "tool requires human approval", nil
		}
	}
	return decision, reason, nil
}

// approvalResults ends a Tool batch at an approval gate. The call at index is
// the one waiting for a human; every other call in the same model response is
// left unexecuted.
//
// Those untouched calls still need a result, and it has to be a real one:
// the assistant message already carries all N tool_calls, and the request the
// provider validates pairs them with N tool messages. Returning nil here made
// Run skip them (it treats a nil result as "nothing to report"), so a resumed
// turn sent N tool_calls with one tool reply and strict providers rejected the
// whole request with 400. The resumed turn only ever fills in the approval, so
// nothing else would ever have produced those messages.
func approvalResults(calls []types.ToolCall, rejected map[int]string, index int, req types.AgentRequest, reason string) []*types.ToolResult {
	results := make([]*types.ToolResult, len(calls))
	call := calls[index]
	pending := &types.AgentPendingApproval{
		RequestID:   approvalID(req, call),
		CallID:      req.CallID,
		ToolCallID:  call.ID,
		ToolName:    call.Name,
		Arguments:   call.Arguments,
		Reason:      reason,
		RequestedAt: time.Now().UTC(),
		Channel:     "agent",
	}
	results[index] = &types.ToolResult{
		Success:         false,
		Error:           "tool approval required",
		Next:            &types.Route{Action: types.NextWaitApproval, Reason: reason},
		PendingApproval: pending,
	}
	// NextProceed, not nil: it keeps the loop's outcome scan from mistaking
	// these for the turn's routing decision, while still producing the tool
	// message the pairing requires.
	for i := range results {
		if i == index {
			continue
		}
		// A call that was already going to be refused keeps its own reason: the
		// batch stopping for approval is not why it did not run.
		if why, ok := rejected[i]; ok {
			results[i] = &types.ToolResult{
				Success: false,
				Error:   why,
				Next:    &types.Route{Action: types.NextProceed},
			}
			continue
		}
		results[i] = &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf(
				"not executed: another Tool call in this batch (%q) is waiting for human approval",
				call.Name,
			),
			Next: &types.Route{Action: types.NextProceed},
		}
	}
	return results
}

func approvalID(req types.AgentRequest, call types.ToolCall) string {
	base := req.AgentTurnID
	if base == "" {
		base = req.CallID
	}
	if base == "" {
		base = "agent"
	}
	return fmt.Sprintf("%s:approval:%s", base, call.ID)
}

func (t *TurnLoop) contextConfig(agent types.AgentConfig) types.ContextConfig {
	config := agent.Context
	capacity := 0
	if sizer, ok := t.model.(ModelContextSizer); ok {
		capacity = sizer.MaxInputTokens(agent.Model)
	}
	if config.MaxInputTokens <= 0 {
		config.MaxInputTokens = capacity
	}
	// Static mismatches here are invisible at runtime: --check-config accepts
	// them and the only symptom is "compaction happens every few rounds". Say it
	// once per agent instead of leaving it to be reverse-engineered from event
	// counts.
	for _, warning := range contextConfigWarnings(agent.Context, capacity) {
		key := agent.Name + "|" + warning
		if _, seen := contextConfigWarningsSeen.LoadOrStore(key, true); seen {
			continue
		}
		logging.Warn(warning, map[string]any{"agent_id": agent.Name, "model": agent.Model.Model})
	}
	return config
}

// contextConfigWarningsSeen keeps the configuration warnings to one line per
// agent: the inputs are static, so repeating them every turn is pure noise.
var contextConfigWarningsSeen sync.Map

// contextConfigWarnings reports configuration that silently changes compaction
// behaviour. A narrowed window is accepted by the loader and produces no error —
// it only shows up as a window that fills far sooner than the model allows, and
// the operator has no way to tell that from a genuinely large conversation.
//
// Ratio ordering (target < threshold < hard limit) is not checked here: the
// loader rejects it outright, because the ordering is a hard invariant of the
// compaction path and a silent clamp would hide which number actually applied.
func contextConfigWarnings(config types.ContextConfig, modelCapacity int) []string {
	var warnings []string
	if config.MaxInputTokens > 0 && modelCapacity > 0 && config.MaxInputTokens < modelCapacity {
		warnings = append(warnings, fmt.Sprintf(
			"context.max_input_tokens=%d narrows the model window (%d). It is a capacity override, not a token-cost cap; compaction triggers proportionally earlier. Use budget.max_input_tokens for cost limits",
			config.MaxInputTokens, modelCapacity))
	}
	return warnings
}

// stepRefusedPrefix marks a refusal that no human could have answered because
// the Agent's HITL is off. It travels inside the reject reason so the decision
// keeps one return shape; the prefix is stripped before the reason reaches an
// event or the model, and only sets Refused on the result.
const stepRefusedPrefix = "step refused: "

// rejectToolCall records a tool invocation that never reached the executor
// (disallowed tool, failed start hook, missing executor). Without this the
// caller sees a tool that was announced by the model but never resolved, so
// the started/failed pair has to be emitted here too.
func (t *TurnLoop) rejectToolCall(
	ctx context.Context, agent types.AgentConfig, req types.AgentRequest, round int,
	original, call types.ToolCall, reason string,
) *types.ToolResult {
	name := original.Name
	if name == "" {
		name = "unknown"
	}
	refused := strings.HasPrefix(reason, stepRefusedPrefix)
	if refused {
		reason = strings.TrimPrefix(reason, stepRefusedPrefix)
	}
	t.emitAgentEvent(ctx, req, round, types.EventToolCallStarted, map[string]any{
		"round":        round,
		"tool_name":    name,
		"tool_call_id": call.ID,
		"arguments":    call.Arguments,
	})
	result := &types.ToolResult{Success: false, Error: reason, Refused: refused}
	if refused {
		result.ErrorClass = types.ToolErrorPermission
	} else {
		result.ErrorClass = types.ClassifyToolError(reason)
	}
	fields := toolFailureEventFields(result, reason)
	fields["round"] = round
	fields["tool_name"] = name
	fields["tool_call_id"] = call.ID
	t.emitAgentEvent(ctx, req, round, types.EventToolCallFailed, fields)
	return result
}

func (t *TurnLoop) executeHook(ctx context.Context, event string, payload types.HookPayload) error {
	hooks := hookExecutorFrom(ctx, t.hooks)
	if hooks == nil {
		return nil
	}
	return hooks.Execute(ctx, event, payload)
}

func (t *TurnLoop) emitErrorHook(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, round int, err error) {
	hooks := hookExecutorFrom(ctx, t.hooks)
	if err == nil || hooks == nil {
		return
	}
	payload := hookPayload(agent, req, round, nil, nil)
	payload.Error = err.Error()
	_ = hooks.Execute(ctx, HookOnError, payload)
}

func (t *TurnLoop) emitToolEndHook(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, round int, call types.ToolCall, result *types.ToolResult) {
	hooks := hookExecutorFrom(ctx, t.hooks)
	if hooks == nil {
		return
	}
	payload := hookPayload(agent, req, round, &call, result)
	if result != nil && result.Error != "" {
		payload.Error = result.Error
	}
	_ = hooks.Execute(ctx, HookOnToolEnd, payload)
}

func hookPayload(agent types.AgentConfig, req types.AgentRequest, round int, call *types.ToolCall, result *types.ToolResult) types.HookPayload {
	payload := types.HookPayload{
		CallID:      req.CallID,
		CallType:    types.CallAgent,
		AgentID:     req.AgentID,
		AgentTurnID: req.AgentTurnID,
		Round:       round,
		ToolResult:  result,
	}
	if call != nil {
		payload.ToolName = call.Name
		payload.ToolCallID = call.ID
		payload.ToolArgs = call.Arguments
	}
	return payload
}

func toolResultContent(result *types.ToolResult) string {
	content := result.Content
	// A result that carries PendingInput has already expressed its request in a
	// structured channel: the UI renders it as a form and the checkpoint keeps it
	// for resume. Flattening the same payload into the text hands the model a JSON
	// blob to paste into its reply, and the user then sees that instead of the
	// question.
	if len(result.Metadata) > 0 && result.PendingInput == nil {
		metadata, err := json.Marshal(result.Metadata)
		if err == nil {
			if content != "" {
				content += "\n"
			}
			content += "Metadata: " + string(metadata)
		}
	}
	if content != "" {
		return content
	}
	if result.Error != "" {
		return result.Error
	}
	return ""
}

// toolResultEventFields builds the payload for a session.tool_call.completed event.
// Unlike toolResultContent (which flattens Metadata into the content string for
// the model), it exposes Metadata keys as top-level fields so analysis tools
// can query them structurally (e.g. jq '.exit_code', '.stdout', '.file').
func toolResultEventFields(result *types.ToolResult) map[string]any {
	content := result.Content
	if result.LogContent != "" {
		content = result.LogContent
	}
	fields := map[string]any{
		"content": content,
	}
	for key, value := range result.Metadata {
		fields[key] = value
	}
	return fields
}

// toolFailureEventFields is the payload for a failed call. The class and the
// retryable flag travel with the event so a consumer can group failures by
// what they need (model fix, policy stop, retry) without parsing the message.
func toolFailureEventFields(result *types.ToolResult, fallback string) map[string]any {
	fields := map[string]any{"error": fallback}
	if result == nil {
		fields["error_class"] = string(types.ClassifyToolError(fallback))
		return fields
	}
	if result.Error != "" {
		fields["error"] = result.Error
	}
	class := result.ErrorClass
	if class == "" {
		class = types.ClassifyToolError(fields["error"].(string))
	}
	fields["error_class"] = string(class)
	if result.Retryable {
		fields["retryable"] = true
	}
	if result.Refused {
		fields["refused"] = true
	}
	return fields
}

func parallelToolsEnabled(agent types.AgentConfig) bool {
	return strings.TrimSpace(agent.Loop.ToolExecution) != "sequential"
}

// contextLimitPhrases covers how providers word "the prompt is too large".
// OpenAI says context_length_exceeded, Anthropic says "prompt is too long",
// gateways say "reduce the length of the messages" — matching one vendor's
// wording means the others silently turn into plain 400s and never trigger
// compaction.
var contextLimitPhrases = []string{
	"context length",
	"context_length_exceeded",
	"context window",
	"maximum context",
	"max context",
	"too many tokens",
	"input too long",
	"input is too long",
	"prompt is too long",
	"prompt too long",
	"token limit",
	"reduce the length",
	"request too large",
	"exceeds the model's maximum context",
}

// contextLimitStatuses are the HTTP statuses a provider uses for an oversized
// prompt. A retryable status (429/5xx) is deliberately excluded: rate limiting
// and outages are handled by the retry path, and compacting the context there
// would throw away history for a problem that is not size-related.
var contextLimitStatuses = map[int]bool{
	0:                                true, // non-HTTP failure: judge by message
	http.StatusBadRequest:            true,
	http.StatusRequestEntityTooLarge: true,
	http.StatusUnprocessableEntity:   true,
}

func isContextLimitError(err error) bool {
	if err == nil {
		return false
	}
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) {
		// 结构化信号优先：provider 的 error.code 与 HTTP 413 是行业约定的
		// 超限标记，比匹配各家措辞可靠。
		if providerErr.IsContextLimit() {
			return true
		}
		if !contextLimitStatuses[providerErr.StatusCode] {
			return false
		}
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range contextLimitPhrases {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

func isRetryableModelError(err error) bool {
	if err == nil {
		return false
	}
	// The provider layer already classifies every HTTP failure (429, any 5xx
	// including 500/529, timeouts, network resets). Prefer that over guessing
	// from the message text, which missed 500 because the phrase list only
	// carried 502/503/504.
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) {
		return providerErr.Retryable()
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range []string{
		"timeout",
		"timed out",
		"temporarily unavailable",
		"service unavailable",
		"connection reset",
		"connection refused",
		"eof",
		"rate limit",
		"too many requests",
		"429",
		"502",
		"503",
		"504",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

// Model-call retry policy. Delays grow exponentially from a base of 200ms and
// stop at 8s; a Retry-After hint from the provider wins over the computed delay
// (capped so a bogus header cannot park the turn for hours). Jitter keeps
// concurrent agents from retrying in lockstep after a shared outage.
const (
	modelRetryBaseDelay       = 200 * time.Millisecond
	modelRetryMaxDelay        = 8 * time.Second
	modelRetryAfterCap        = 2 * time.Minute
	modelRetryWaitBudget      = 4 * time.Minute
	modelRetryJitterPermille  = 200 // ±20%
	modelRetryMaxBackoffShift = 6
)

// modelRetryDelay returns how long to wait before retry number attempt (1-based).
func modelRetryDelay(attempt int, err error) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) && providerErr.RetryAfter > 0 {
		if providerErr.RetryAfter > modelRetryAfterCap {
			return modelRetryAfterCap
		}
		return providerErr.RetryAfter
	}
	delay := modelRetryBaseDelay << uint(minInt(attempt-1, modelRetryMaxBackoffShift))
	if delay > modelRetryMaxDelay {
		delay = modelRetryMaxDelay
	}
	spread := int64(delay) * modelRetryJitterPermille / 1000
	if spread <= 0 {
		return delay
	}
	return delay - time.Duration(spread) + time.Duration(rand.Int64N(2*spread))
}

// addProviderErrorFields copies the structured provider classification into a
// log entry so a failure is diagnosable without parsing the message text.
func addProviderErrorFields(fields map[string]any, err error) {
	var providerErr *types.ProviderError
	if !errors.As(err, &providerErr) {
		return
	}
	fields["error_kind"] = string(providerErr.Kind)
	fields["status_code"] = providerErr.StatusCode
	fields["retry_after_ms"] = providerErr.RetryAfter.Milliseconds()
	if providerErr.RetryForbidden {
		fields["retry_forbidden"] = true
	}
	if providerErr.DisplayMessage != "" {
		fields["display_message"] = providerErr.DisplayMessage
	}
	if providerErr.DisplayTip != "" {
		fields["display_tip"] = providerErr.DisplayTip
	}
	if len(providerErr.Actions) > 0 {
		fields["actions"] = strings.Join(providerErr.Actions, ",")
	}
}

func sleepModelRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}

func loopStateSnapshot(
	lastToolSignature string,
	sameToolCalls, noProgressRounds, sameModelTexts int,
	usedTools, successfulTools map[string]bool,
	failureStreaks map[string]int,
	softenedFailures map[string]bool,
) types.AgentLoopState {
	return types.AgentLoopState{
		LastToolSignature: lastToolSignature,
		SameToolCalls:     sameToolCalls,
		NoProgressRounds:  noProgressRounds,
		SameModelTexts:    sameModelTexts,
		FailureStreaks:    copyIntMap(failureStreaks),
		SoftenedFailures:  copyBoolMap(softenedFailures),
		UsedTools:         sortedBoolKeys(usedTools),
		SuccessfulTools:   sortedBoolKeys(successfulTools),
	}
}

func copyBoolMap(source map[string]bool) map[string]bool {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]bool, len(source))
	for key, value := range source {
		if value {
			out[key] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func copyIntMap(source map[string]int) map[string]int {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]int, len(source))
	for key, value := range source {
		if value > 0 {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sortedBoolKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key, value := range values {
		if value {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// ensureToolCallIDs gives every call a stable id. The loop's event pairing and
// the provider's tool_call/tool message pairing both key on this value, so it has
// to be assigned exactly once, before either sees it.
func ensureToolCallIDs(calls []types.ToolCall, round int) []types.ToolCall {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("tc-%d-%d", round, i)
		}
	}
	return calls
}

func toolCallSignature(calls []types.ToolCall) string {
	type stableToolCall struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments,omitempty"`
	}
	stable := make([]stableToolCall, 0, len(calls))
	for _, call := range calls {
		stable = append(stable, stableToolCall{Name: call.Name, Arguments: call.Arguments})
	}
	return hashJSON(stable)
}

// resetFailureStreaks clears the failure counters for one tool, called when a
// call to it succeeds: a working call means the failure mode is no longer
// blocking progress, even if the same class appears again later.
func resetFailureStreaks(streaks map[string]int, tool string) {
	prefix := tool + "\x00"
	for key := range streaks {
		if strings.HasPrefix(key, prefix) {
			delete(streaks, key)
		}
	}
}

// resetSoftenedFailures clears the warn-once marks for one tool, called when a
// call to it succeeds: the next failure streak should get its own warning.
func resetSoftenedFailures(softened map[string]bool, tool string) {
	prefix := tool + "\x00"
	for key := range softened {
		if strings.HasPrefix(key, prefix) {
			delete(softened, key)
		}
	}
}

// failureStreakNotice is the one-time nudge handed to the model when a tool
// keeps failing with the same error class. It names the pattern and the way
// out, mirroring the repeated-read guard.
func failureStreakNotice(tool string, class types.ToolErrorClass, cap int) string {
	return fmt.Sprintf(
		"[system] %s has failed %d times in a row with %s errors. Read the error, change the approach "+
			"(different arguments, a different tool, or report the blocker), or stop and explain. "+
			"Repeating this class of failure again ends this turn with a stuck-guard failure.",
		tool, cap, class)
}

func maxFailureStreak(streaks map[string]int) int {
	max := 0
	for _, count := range streaks {
		if count > max {
			max = count
		}
	}
	return max
}

func sameFailureCap(stuck types.StuckConfig) int {
	if stuck.MaxSameFailureClass > 0 {
		return stuck.MaxSameFailureClass
	}
	return types.DefaultMaxSameFailureClass
}

func stuckReason(stuck types.StuckConfig, sameToolCalls, noProgressRounds, sameModelTexts, repeatedReads, sameFailures int) string {
	if stuck.MaxSameToolCalls > 0 && sameToolCalls >= stuck.MaxSameToolCalls {
		return fmt.Sprintf("same Tool call repeated %d times", sameToolCalls)
	}
	if stuck.MaxNoProgressRounds > 0 && noProgressRounds >= stuck.MaxNoProgressRounds {
		return fmt.Sprintf("no measurable progress for %d rounds", noProgressRounds)
	}
	if stuck.MaxSameModelTexts > 0 && sameModelTexts >= stuck.MaxSameModelTexts {
		return fmt.Sprintf("same model response repeated %d times", sameModelTexts)
	}
	// A read-only call that keeps returning the same bytes has nothing left to
	// tell the model. This is a different signal from "same Tool call": the
	// calls may be spread across rounds that each also did something else.
	if repeatedReads >= repeatedReadCap(stuck) {
		return fmt.Sprintf("the same read returned %d times with no write in between", repeatedReads)
	}
	if sameFailures >= sameFailureCap(stuck) {
		return fmt.Sprintf("the same tool kept failing with the same error class %d times", sameFailures)
	}
	return ""
}

// toolResultEvidenceKey identifies the content a tool result carries so the
// progress counter can tell a new answer from the same bytes again.
func toolResultEvidenceKey(result *types.ToolResult) string {
	content := toolResultContent(result)
	if content == "" && len(result.RecordRefs) == 0 {
		return ""
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(content))
	for _, ref := range result.RecordRefs {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ref))
	}
	return fmt.Sprintf("%x:%d", h.Sum64(), len(content))
}

// lastAssistantText returns the most recent non-empty assistant text already in
// the context, used as the partial answer when the round budget runs out.
func lastAssistantText(messages []types.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role == "assistant" && strings.TrimSpace(message.Content) != "" {
			return strings.TrimSpace(message.Content)
		}
	}
	return ""
}

func completionFeedback(
	config types.CompletionConfig,
	structured *types.StructuredOutput,
	parsed any,
	usedTools map[string]bool,
	successfulTools map[string]bool,
	toolCalls int,
	workspaceOps []types.WorkspaceOperation,
) string {
	var missing []string
	if config.RequireTool && toolCalls == 0 {
		missing = append(missing, "at least one Tool call is required")
	}
	for _, name := range config.RequiredTools {
		if !usedTools[name] {
			missing = append(missing, fmt.Sprintf("Tool %q must be called", name))
		}
		if config.RequireToolSuccess && !successfulTools[name] {
			missing = append(missing, fmt.Sprintf("Tool %q must succeed", name))
		}
	}
	if config.RequireWorkspaceRead && !hasWorkspaceOperation(workspaceOps, "read") {
		missing = append(missing, "a Workspace read is required")
	}
	if config.RequireWorkspaceChange && !hasWorkspaceOperation(workspaceOps, "write") {
		missing = append(missing, "a Workspace write is required")
	}
	if config.RequireStructuredOutput && (structured == nil || parsed == nil) {
		missing = append(missing, "structured output is required")
	}
	return strings.Join(missing, "; ")
}

func hasWorkspaceOperation(operations []types.WorkspaceOperation, kind string) bool {
	for _, operation := range operations {
		if operation.Kind == kind {
			return true
		}
	}
	return false
}

func routeFromAction(action types.NextAction) *types.Route {
	if action == "" {
		action = types.NextProceed
	}
	return &types.Route{Action: action}
}

func routeFromParsed(parsed any) *types.Route {
	object, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	value, ok := object["next"]
	if !ok {
		value = object
	}
	next, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	action, _ := next["action"].(string)
	if action == "" {
		return nil
	}
	route := &types.Route{
		Action:     normalizeRouteAction(action),
		Reason:     stringFromMap(next, "reason"),
		CallerTeam: stringFromMap(next, "caller_team"),
	}
	if rawTeams, ok := next["teams"].([]any); ok {
		for _, raw := range rawTeams {
			if team, ok := raw.(string); ok {
				route.Teams = append(route.Teams, team)
			}
		}
	}
	return route
}

func normalizeStructuredRoute(structured *types.StructuredOutput, route *types.Route) *types.Route {
	if structured == nil || route == nil {
		return route
	}
	if route.Action == types.NextAction("complete") ||
		route.Action == types.NextAction("wait_input") {
		return &types.Route{Action: types.NextProceed, Reason: "structured Agent completed"}
	}
	return route
}

// normalizeRouteAction preserves compatibility with older Agent prompts while
// keeping lifecycle terms out of Flow/Team orchestration.
func normalizeRouteAction(action string) types.NextAction {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", "complete", "wait_input":
		return types.NextProceed
	default:
		return types.NextAction(action)
	}
}

// structuredSummary renders a structured result that declares no reply field.
// Returning the raw JSON would leak the envelope into the conversation, so the
// fields are flattened into one readable line instead.
func structuredSummary(parsed any) string {
	object, ok := parsed.(map[string]any)
	if !ok || len(object) == 0 {
		return ""
	}
	for _, key := range []string{"summary", "message", "text", "conclusion", "answer", "result"} {
		if value, isString := object[key].(string); isString && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}

	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		switch value := object[key].(type) {
		case string:
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				parts = append(parts, key+"="+trimmed)
			}
		case bool, float64, int, int64:
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		case []any:
			items := make([]string, 0, len(value))
			for i, item := range value {
				if i >= 3 {
					items = append(items, "…")
					break
				}
				if text := summarizeArrayItem(item); text != "" {
					items = append(items, text)
				}
			}
			if len(items) > 0 {
				parts = append(parts, key+"="+strings.Join(items, "; "))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	line := strings.Join(parts, " ")
	if runes := []rune(line); len(runes) > 300 {
		line = string(runes[:300]) + " …"
	}
	return line
}

// summarizeArrayItem renders one structured array element. Elements are often
// {question, answer} pairs (repo-info's checks), and %v would leak Go's
// map[...] syntax into the reply.
func summarizeArrayItem(item any) string {
	switch typed := item.(type) {
	case string:
		return typed
	case map[string]any:
		if answer, ok := typed["answer"].(string); ok && strings.TrimSpace(answer) != "" {
			if question, hasQuestion := typed["question"].(string); hasQuestion && strings.TrimSpace(question) != "" {
				return strings.TrimSpace(question) + "→" + strings.TrimSpace(answer)
			}
			return strings.TrimSpace(answer)
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, key := range keys {
			if text, isString := typed[key].(string); isString && strings.TrimSpace(text) != "" {
				pairs = append(pairs, key+"="+strings.TrimSpace(text))
			}
		}
		return strings.Join(pairs, ",")
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func stringFromParsed(parsed any, key string) string {
	object, ok := parsed.(map[string]any)
	if !ok {
		return ""
	}
	return stringFromMap(object, key)
}

func stringFromMap(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

func (t *TurnLoop) buildToolSchemas(agent types.AgentConfig) []types.JSONSchema {
	return t.buildToolSchemasFiltered(context.Background(), agent, nil)
}

// buildToolSchemasFiltered is buildToolSchemas with the withheld-tool set
// subtracted, so a tool the policy layer will refuse is never advertised to the
// model in the first place.
//
// The distinction matters and is the reason this is not simply a policy check.
// A tool that is advertised and then refused at call time costs the model a
// wasted round trip and, worse, teaches it that the refusal is unreliable: it
// sees Bash in its schema, calls it, gets a refusal, and has no way to tell
// "this agent may not use Bash" from "that particular command was rejected".
// Removing it from the schema makes the capability genuinely absent, which is
// what the design says it is — an agent with private knowledge does not get
// Bash, full stop.
//
// withheld is a set rather than a predicate so this function stays free of
// context and I/O: the caller computes the set once per turn (it is a directory
// walk, not a per-token cost) and both enforcement points read the same answer.
// A nil set withholds nothing, which is what keeps the ~30 test call sites that
// use the public buildToolSchemas unaffected.
func (t *TurnLoop) buildToolSchemasFiltered(ctx context.Context, agent types.AgentConfig, withheld map[string]string) []types.JSONSchema {
	var schemas []types.JSONSchema

	// builtinSchemas is what makes a builtin tool VISIBLE to the model; the
	// tool registry (internal/app) is what makes it EXECUTABLE. Registering a
	// tool there and forgetting it here has no symptom at all — the loop below
	// skips an unknown name silently, the model never learns the tool exists,
	// and every test that only exercises the executor still passes.
	//
	// So: an entry here is a DUPLICATE of the tool's own Parameters(), and the
	// two must stay in sync. Parameters() is the source of truth; copy its
	// descriptions verbatim rather than paraphrasing them, because the
	// descriptions carry the semantics (when the effect lands, what this action
	// does NOT do) that make the model call the tool correctly. A thin
	// description degrades the model's behaviour invisibly.
	// TestBuildToolSchemasIncludesDefine guards the Define entry.
	builtinSchemas := map[string]types.JSONSchema{
		"Read": {
			Name: "Read", Type: "object",
			Description: "Read a file's contents. A path starting with heron:// names a definition built into the engine and is read from the binary, not from the workspace.\n\n" +
				"Use Read rather than a shell command (cat, head, tail) to inspect files: the shell's output is not a workspace read. " +
				"Defaults to the whole file; pass line_start/line_end or max_bytes when only a region is needed. " +
				"A missing file returns an error naming the path.",
			Properties: map[string]types.JSONProperty{
				"file":       {Type: "string", Description: "Path to the file to read"},
				"line_start": {Type: "integer", Description: "1-based first line to read"},
				"line_end":   {Type: "integer", Description: "1-based last line to read"},
				"max_bytes":  {Type: "integer", Description: "Maximum bytes to return"},
			},
			Required: []string{"file"},
		},
		"Write": {
			Name: "Write", Type: "object",
			Description: "Write a file in one of three modes. " +
				"mode=create writes a new file and FAILS if the path already exists. " +
				"mode=replace (the default) overwrites the whole file, so content must be the complete new text. " +
				"mode=edit replaces old_text with new_text inside an existing file: old_text must match exactly once " +
				"(zero matches and multiple matches both fail), and base_revision must be the revision a prior Read returned " +
				"so a concurrent change is detected instead of silently overwritten. " +
				"Prefer mode=edit for changing part of a file: replace requires knowing the whole file and silently drops " +
				"anything you leave out.",
			Properties: map[string]types.JSONProperty{
				"file":    {Type: "string", Description: "Path to write"},
				"content": {Type: "string", Description: "Complete file content. Required for create and replace; ignored in edit mode (edit derives content from old_text/new_text)"},
				"mode": {Type: "string", Enum: []string{"create", "replace", "edit"},
					Description: "create = new file only, fails if it exists; replace = overwrite the whole file (default); edit = surgical replacement of old_text"},
				"base_revision": {Type: "string", Description: "Revision returned by Read. Required in edit mode, optional elsewhere as an optimistic-lock check"},
				"old_text":      {Type: "string", Description: "Exact existing text to replace. Required in edit mode; must occur exactly once in the file"},
				"new_text":      {Type: "string", Description: "Replacement text for edit mode"},
			},
			Required: []string{"file"},
		},
		"Bash": {
			Name: "Bash", Type: "object",
			Description: "Run a shell command in the workspace and return its stdout, stderr and exit code. Every command has a deadline: timeout_ms defaults to 1800000 (30 minutes).\n\n" +
				"A foreground call waits up to yield_time_ms (default 120000 = 2 minutes) for the command to finish. If it is still running then, the call returns the output so far with a bash_id and the command keeps running: call Bash with bash_id (and optional yield_time_ms) to wait for new output or exit, or Bash with bash_id and stop=true to terminate it. Output returned by a poll is only what is new since the previous call.\n\n" +
				"Use Bash for builds, tests, package managers, git and other terminal work. For files use the dedicated tools instead: Read to read, Write to change, Grep to search contents, Glob to find paths — not cat/head/tail, sed/awk, find/ls, or echo redirection.\n" +
				"- Issue independent commands as separate Bash calls in one message; chain dependent steps with &&.\n" +
				"- Pass cwd (relative to the workspace root) instead of prefixing every command with `cd <dir> &&`.\n" +
				"- A non-zero exit code is a failed call even when stdout has text: read the exit code and stderr before retrying, and do not repeat an identical failing command.\n" +
				"- A refusal from permissions or a guard is final: do not retry the same effect through another command or tool.\n" +
				"- Never run commands that wait for input or open an editor. Start servers/background children with output redirected to a file and stop them by PID; never block reading a long-lived child's pipe.\n" +
				"- Long commands: pass a larger timeout_ms when you know the work is slow; poll a yielded bash_id with a generous yield_time_ms instead of re-running the command.",
			Properties: map[string]types.JSONProperty{
				"command":          {Type: "string", Description: "Shell command to execute"},
				"stdin":            {Type: "string", Description: "Optional standard input"},
				"cwd":              {Type: "string", Description: "Working directory relative to the workspace root; defaults to the workspace root"},
				"timeout_ms":       {Type: "integer", Description: "Optional timeout in milliseconds"},
				"max_output_bytes": {Type: "integer", Description: "Maximum stdout/stderr bytes returned"},
				"bash_id":          {Type: "string", Description: "Handle of a command returned earlier as still running: poll it or stop it instead of passing command"},
				"yield_time_ms":    {Type: "integer", Description: "Milliseconds to wait before returning control. For a new command: default 120000; for polling a bash_id: default 60000"},
				"stop":             {Type: "boolean", Description: "With bash_id: terminate the running command (process group) and return its final output"},
			},
			Required: []string{},
		},
		"WebSearch": {
			Name: "WebSearch", Type: "object",
			Properties: map[string]types.JSONProperty{
				"query":        {Type: "string", Description: "Search query"},
				"domains":      {Type: "array", Description: "Optional domains to restrict the search to"},
				"max_results":  {Type: "integer", Description: "Maximum number of results"},
				"recency_days": {Type: "integer", Description: "Optional recency window in days"},
			},
			Required: []string{"query"},
		},
		"WebFetch": {
			Name: "WebFetch", Type: "object",
			Properties: map[string]types.JSONProperty{
				"url":       {Type: "string", Description: "HTTP or HTTPS URL"},
				"max_bytes": {Type: "integer", Description: "Maximum response bytes"},
			},
			Required: []string{"url"},
		},
		"CodeNav": {
			Name: "CodeNav", Type: "object",
			Properties: map[string]types.JSONProperty{
				"operation": {Type: "string", Description: "definition, references, symbols, hover, or diagnostics", Enum: []string{"definition", "references", "symbols", "hover", "diagnostics"}},
				"file":      {Type: "string", Description: "Workspace-relative source file"},
				"line":      {Type: "integer", Description: "1-based line"},
				"column":    {Type: "integer", Description: "1-based column"},
				"symbol":    {Type: "string", Description: "Optional symbol name"},
			},
			Required: []string{"operation"},
		},
		"AskUserQuestion": {
			Name: "AskUserQuestion", Type: "object",
			Properties: map[string]types.JSONProperty{
				"question":     {Type: "string", Description: "Question to show the user"},
				"options":      {Type: "array", Description: "Optional answer choices. Use for a single choice; do not combine with fields"},
				"header":       {Type: "string", Description: "Optional short label"},
				"multi_select": {Type: "boolean", Description: "Whether multiple choices may be selected"},
				"fields":       {Type: "array", Description: `Structured form: collect several values in one pause. Each item is {"name": string (required, unique), "type": "string"|"number"|"boolean"|"enum" (default string), "description": string, "options": string[] (required when type is enum), "required": bool, "default": string}. Example: [{"name":"repo","description":"target repository"},{"name":"mode","type":"enum","options":["read","write"],"required":true}]`},
			},
			Required: []string{"question"},
		},
		"Grep": {
			Name: "Grep", Type: "object",
			Description: "Search file contents for a pattern (plain text unless regex=true) and return file:line matches. path limits the search to a file or directory; include filters by filename (e.g. *.go); ignore_case, regex, max_results and max_chars shape the result.\n" +
				"- Use Grep rather than a shell grep/rg: it applies the caller's path restrictions and returns matches in one place.\n" +
				"- Start narrow (a directory or an include pattern); widen only when the first search misses.\n" +
				"- An empty result means the pattern is not in the searched scope, not that the file is missing.",
			Properties: map[string]types.JSONProperty{
				"pattern":     {Type: "string", Description: "Text or regular expression to search for"},
				"path":        {Type: "string", Description: "File or directory to search in"},
				"include":     {Type: "string", Description: "Optional filename pattern such as *.go"},
				"regex":       {Type: "boolean", Description: "Interpret pattern as a regular expression"},
				"ignore_case": {Type: "boolean", Description: "Ignore case when matching"},
				"max_results": {Type: "integer", Description: "Maximum number of matching lines"},
				"max_chars":   {Type: "integer", Description: "Maximum result characters"},
			},
			Required: []string{"pattern"},
		},
		"Glob": {
			Name: "Glob", Type: "object",
			Description: "List paths matching a glob pattern (e.g. **/*.go), matched from the workspace root. include_dirs includes directories; max_results bounds the list.\n" +
				"- Use Glob to discover paths, then Read the one you need instead of guessing a path you have not seen.\n" +
				"- A narrow pattern is cheaper than a broad one that returns hundreds of paths.",
			Properties: map[string]types.JSONProperty{
				"pattern":      {Type: "string", Description: "Glob pattern (e.g., **/*.go)"},
				"max_results":  {Type: "integer", Description: "Maximum number of paths"},
				"include_dirs": {Type: "boolean", Description: "Include directories"},
			},
			Required: []string{"pattern"},
		},
		"TodoWrite": {Name: "TodoWrite", Type: "object", Properties: map[string]types.JSONProperty{"items": {Type: "array", Description: "List of todo items"}}},
		"TodoRead":  {Name: "TodoRead", Type: "object", Properties: map[string]types.JSONProperty{}},
		"Spawn": {
			Name: "Spawn", Type: "object",
			Description: "Spawn dynamic agent instances and execute them. wait=true blocks until children finish; wait=false returns handles immediately. Instances are reused by key and keep persistent state.",
			Properties: map[string]types.JSONProperty{
				"agent":   {Type: "string", Description: "Target agent id; defaults to the spawning agent itself"},
				"item":    {Type: "any", Description: "Single task item (any JSON value) delivered to the child instance"},
				"items":   {Type: "array", Description: "Multiple task items; one child instance per item, executed in parallel"},
				"wait":    {Type: "boolean", Description: "true: block until children finish; false: return handles immediately (deliver=parent collects later with Collect; deliver=downstream children run in the Team DAG)"},
				"deliver": {Type: "string", Enum: []string{"parent", "downstream"}, Description: "parent: results return to you; downstream: results are published as records of your call (downstream calls wait for you and all your spawned children)"},
				"key":     {Type: "string", Description: "Instance key to reuse a given instance number (with its state); only valid with a single item"},
			},
		},
		"ListTeams": {
			Name: "ListTeams", Type: "object",
			Description: "List the Teams you may hand work to: what each is for, what it can read, what record it produces and what the record's fields mean. Optional when the Team tool's subagent_type enum already names the targets.",
			Properties:  map[string]types.JSONProperty{},
		},
		"Team": {
			Name: "Team", Type: "object",
			Description: "Hand work to another Team. Runs in the background and returns a task handle immediately; the Team's answer arrives later as this call's result.",
			Properties: map[string]types.JSONProperty{
				"description":       {Type: "string", Description: "A short (3-5 word) description of the task, shown to the user while it runs"},
				"prompt":            {Type: "string", Description: "The task for the Team to perform: goal, evidence, scope, acceptance criteria, authorization"},
				"subagent_type":     {Type: "string", Description: "The Team to hand the work to; the enum lists every target this Agent may activate"},
				"task_key":          {Type: "string", Description: "Business key of this task (e.g. repoA-143). Required when the target Team uses lifecycle isolated: the same key continues the same Team instance later."},
				"continue_of":       {Type: "string", Description: "Continue an existing isolated task by its task_key, or \"last\" for the most recent task this instance dispatched to the target Team; the engine reopens a closed instance."},
				"run_in_background": {Type: "boolean", Description: "Run the Team without blocking this turn (default true)"},
				"params":            {Type: "object", Description: "Structured values this dispatch hands to the Team's command calls and prompt; a command call reads them as ${dispatch.<key>}"},
				"records":           {Type: "array", Description: "Flow record names to hand to the Team as structured input, in addition to what its binding inputs declare; name only records you can read or produced yourself"},
			},
			Required: []string{"description", "prompt", "subagent_type"},
		},
		"TeamSession": {
			Name: "TeamSession", Type: "object",
			Description: "Read or close the tasks you dispatched: status of one task by task_key, the list of all tasks this Team instance dispatched, or a soft close (records and transcript are kept; dispatching the same task_key again reopens it).",
			Properties: map[string]types.JSONProperty{
				"action":   {Type: "string", Enum: []string{"status", "list", "tree", "close"}, Description: "status: one task by task_key; list: every task this instance dispatched; tree: tasks grouped by task context; close: soft-close a task and its sub-tasks"},
				"task_key": {Type: "string", Description: "Business key of the task (required for action=status|close)"},
			},
			Required: []string{"action"},
		},
		"Collect": {
			Name: "Collect", Type: "object",
			Description: "Collect results of spawned children from asynchronous Spawn calls (wait=false) and of long-running MCP tool calls that returned a task handle. Team results are delivered automatically as a tool result — do not call Collect to wait for a Team. Running handles return pending entries instead of blocking; wait_ms bounds the wait (default 5000, max 30000). Failed children are reported per handle.",
			Properties: map[string]types.JSONProperty{
				"handles": {Type: "array", Description: "Handles (task ids) returned by asynchronous Spawn calls; not for Team tasks"},
				"wait_ms": {Type: "integer", Description: "Maximum milliseconds to wait for running Spawn children (default 5000, max 30000); 0 returns pending states immediately. Team handles never wait."},
			},
			Required: []string{"handles"},
		},
		"ScheduleWakeup": {
			Name: "ScheduleWakeup", Type: "object",
			Description: "Schedule a one-off wake-up for yourself at a later time. When it fires you get back your own note plus what changed meanwhile. It fires once — it is not a cron. Use it only for things nothing will notify you about; work handed to Team or Spawn already notifies you when it finishes.",
			Properties: map[string]types.JSONProperty{
				"when": {Type: "string", Description: "A duration like \"30m\", \"6h\", \"2d\", or an RFC3339 timestamp with a timezone"},
				"note": {Type: "string", Description: "What your future self should check, and what to do about what it finds. Handed back verbatim."},
			},
			Required: []string{"when", "note"},
		},
		"CancelWakeup": {
			Name: "CancelWakeup", Type: "object",
			Description: "Cancel a wake-up you scheduled earlier. Cancelling one that already fired is a no-op.",
			Properties: map[string]types.JSONProperty{
				"wakeup_id": {Type: "string", Description: "The wakeup_id returned by ScheduleWakeup"},
			},
			Required: []string{"wakeup_id"},
		},
		"State": {
			Name: "State", Type: "object",
			Description: "Read and update your own todo state (confirmed / open_questions / decisions / next_steps / goal). Use action=add to append a todo, action=remove to delete by id, action=update to rewrite an entry, action=list to list all entries of a field, and action=get to read one entry. Omit field with action=list to read the index of every block.",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"add", "remove", "update", "list", "get"}, Description: "The state operation to perform"},
				"field":  {Type: "string", Enum: []string{"goal", "confirmed", "open_questions", "decisions", "next_steps", "workspace", "record_ids"}, Description: "Which state field to operate on"},
				"text":   {Type: "string", Description: "Entry content for add/update, or the new goal for action=add with field=goal"},
				"id":     {Type: "string", Description: "Entry id for remove/update/get (workspace path or record value where applicable)"},
			},
			Required: []string{"action"},
		},
		// ReadKnowledge used to live here: a tool that fetched one knowledge
		// entry by id from the in-memory index. It is gone with the index —
		// knowledge is read with Read/Grep/Glob at a path, and the pointer
		// block in internal/knowledge/pointer.go tells the model where those
		// paths are. See docs/configuration/knowledge.md.
		// Mirrors (*DefineTool).Parameters() in define_tool.go. The schema is
		// restated rather than derived because Parameters() builds a generic
		// map[string]any while this map is typed; the guard test asserts the
		// two agree on the parts that matter (names, required set, enums).
		"Config": {
			Name: "Config", Type: "object",
			Description: "Read the configuration this runtime is currently serving: the Flow graph (entry, bindings, " +
				"can_activate edges), each Team's calls and inputs, and each Agent's system prompt, model and tools. " +
				"Sections are optional; asking for none returns the Flow graph only, because that is the smallest " +
				"answer that still explains where a turn can go. This is the published snapshot, not the files on " +
				"disk: overrides from settings.json and bindings added by the engine are already applied.",
			Properties: map[string]types.JSONProperty{
				"section": {Type: "string", Enum: []string{"flow", "teams", "agents", "models", "all"},
					Description: "Which section to return. flow = the graph and its edges; teams = call definitions and inputs; " +
						"agents = system prompt text, model and tools; models = the registry overview without credentials; " +
						"all = every section in one response. Default flow."},
				"name": {Type: "string",
					Description: "Optional binding or Agent name. When set, only that entry is returned for teams/agents."},
			},
		},
		"Record": {
			Name: "Record", Type: "object",
			Description: "Read what already happened in this conversation: the ordered event timeline " +
				"(turn start/end, team turns with their next action, agent turns, tool calls) and the " +
				"Flow-scope records that were published. Use it to answer \"why did the last turn stop " +
				"where it did\" before changing any configuration. For the session the caller is part of " +
				"it returns the timeline; for another session id it returns only each turn's terminal " +
				"facts, so a thread found in the logs can be followed without reading that session's " +
				"raw output.",
			Properties: map[string]types.JSONProperty{
				"layer": {Type: "string", Enum: []string{"all", "flow", "team", "agent", "trace"},
					Description: "Which layer to report. flow = turn and team-turn events (where the work went); " +
						"team = agent turns and command turns (who ran); agent = model responses and tool calls " +
						"(what was tried); trace = the same events paired into spans with durations, which is how " +
						"you answer where the time went; all = every layer. Default all."},
				"limit": {Type: "integer",
					Description: "How many of the most recent events to return. Default 40, maximum 200."},
				"session_id": {Type: "string",
					Description: "Optional. The current session returns its timeline. Another session id returns only its turns' terminal facts (turn_id, input, stop_reason, awaiting, reply) — enough to follow an id found with Logs(scope=all); its event timeline stays out of reach."},
			},
		},
		"Logs": {
			Name: "Logs", Type: "object",
			Description: "Read the engine's own log for one day and filter it: by level, by this conversation's " +
				"session id, or by a substring. The log carries what the event stream does not — transport " +
				"errors, retries, compaction, budget checks — so it is where a failure that never became a " +
				"turn event shows up. Defaults to the current session; scope=all widens it to every session " +
				"in this workspace, which is what a periodic review wants.",
			Properties: map[string]types.JSONProperty{
				"date": {Type: "string",
					Description: "Day to read as YYYY-MM-DD. Default: today. Logs are split by day, not by session."},
				"scope": {Type: "string", Enum: []string{"session", "all"},
					Description: "session = only lines carrying this conversation's flow_session_id (the default); " +
						"all = every session in this workspace, for a periodic review."},
				"session_id": {Type: "string",
					Description: "Optional; must be the current session when set. Present so a caller that already has the id can pass it."},
				"level": {Type: "string", Enum: []string{"debug", "info", "warn", "error"},
					Description: "Minimum level to include. Default info: debug lines exist only when the workspace asked for debug logging."},
				"span_id": {Type: "string",
					Description: "Only lines written inside this span. A span id is what Record(layer=trace) and " +
						"GET /api/sessions/{id}/trace report as a span's id, so this is how one line of a log is tied " +
						"to the unit of work it happened in."},
				"contains": {Type: "string",
					Description: "Only lines whose raw text contains this substring, case-insensitive."},
				"limit": {Type: "integer",
					Description: "How many of the most recent matching lines to return. Default 100, maximum 500."},
			},
		},
		"Knowledge": {
			Name: "Knowledge", Type: "object",
			Description: "Read, distill and curate the workspace knowledge wiki. " +
				"action=learn distills events added since the last checkpoint for one session (session_id) or every session " +
				"into structured Markdown pages under .agents/knowledge/<topic>/, overwriting an existing page when a matching one exists. " +
				"action=gc archives active pages whose expires_at has passed. " +
				"action=list returns page metadata filtered by scope, kind, topic, tag, status and a result limit. " +
				"action=find full-text searches pages via the derived index (id, title, summary, keys, tags, body) for query. " +
				"action=read returns one page (id or topic/id) with transclusions ![[...]] expanded plus its links and backlinks. " +
				"action=links returns a page's outbound links and backlinks. action=graph returns the link graph induced by the filters. " +
				"action=tags lists tags with counts. action=reindex rebuilds the derived search/link index from files. " +
				"action=curate asks the summary model to review page metadata and propose archive/merge operations; it only " +
				"plans unless apply=true. Returns a JSON report.",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"learn", "gc", "list", "find", "read", "links", "graph", "tags", "reindex", "curate"},
					Description: "learn = distill new events into knowledge pages; gc = archive pages whose expires_at has passed; " +
						"list = return page metadata; find = full-text search; read = read one page with transclusions expanded and links; " +
						"links = outbound links and backlinks; graph = link graph; tags = tag counts; reindex = rebuild the derived index; curate = propose archive/merge operations."},
				"session_id": {Type: "string",
					Description: "Optional for learn: one session id to distill. Omit to distill every session in this workspace."},
				"model": {Type: "string",
					Description: "Optional summary/curation model name. Omit to use the configured summary model or the default model."},
				"scope": {Type: "string", Enum: []string{"flow", "team", "agent"},
					Description: "Optional scope filter for list, find, graph and curate."},
				"kind": {Type: "string", Enum: []string{"fact", "rule", "preference", "procedure", "decision", "lesson"},
					Description: "Optional kind filter for list, find, graph and curate."},
				"topic": {Type: "string",
					Description: "Optional topic slug filter for list, find, graph and curate."},
				"tag": {Type: "string",
					Description: "Optional tag slug filter for list, find, graph and curate."},
				"id": {Type: "string",
					Description: "Page id or topic/id, required for read and links."},
				"query": {Type: "string",
					Description: "Required for find: words matched against metadata and body text. Optional for list."},
				"status": {Type: "string", Enum: []string{"active", "archived", "all"},
					Description: "Optional status filter for list; default active."},
				"limit": {Type: "integer",
					Description: "Optional maximum number of entries returned by list, find or graph (default 50/200, maximum 200/1000)."},
				"apply": {Type: "boolean",
					Description: "For curate: apply the validated operations. Default false returns the plan only."},
			},
			Required: []string{"action"},
		},
		"Define": {
			Name: "Define", Type: "object",
			Description: "Create or update this engine's Agent and Team definitions from a spec. " +
				"The definitions are written, validated and published immediately, but they take effect on the NEXT turn — " +
				"nothing already scheduled in the current turn can be retargeted to them. " +
				"action=create_agent writes one agent definition only: it is NOT added to any team and NOT bound into the flow, " +
				"so an agent created this way is valid but never scheduled until a create_team call references it. " +
				"action=create_team writes one team definition, creates any agent its calls reference but the tree does not have, " +
				"and binds the team into the flow when spec.bind is present. " +
				"mode=create fails if the target already exists; mode=upsert merges the spec into the existing definition " +
				"(nested objects merge by key; lists such as tools.builtin, skills, knowledge and rules are replaced wholesale; " +
				"body is replaced wholesale; omitted fields are preserved).",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"create_agent", "create_team"}, Description: "What to define: create_agent writes one agent definition, create_team writes one team definition (plus the agents its calls need, plus its flow binding)"},
				"mode":   {Type: "string", Enum: []string{"create", "upsert"}, Description: "create (default) fails if the name already exists; upsert merges the spec into the existing definition, preserving omitted fields"},
				"template": {Type: "string", Description: "Optional built-in template to start from. Valid names: " +
					strings.Join(definitions.TemplateNames(), ", ") +
					". Omit for the built-in default shape."},
				"spec": {Type: "object", Description: "The definition content. " +
					"create_agent: name (required), persona.role/persona.goal/persona.backstory, model, " +
					"tools.builtin (list), skills (list), knowledge (list), rules (list), loop, hitl, body (the system prompt markdown). " +
					"create_team: id (required), goal, state, output, " +
					"calls (map of callName -> {type, agent, responsibility, depends_on, output}), " +
					"agent_specs (map of agentID -> agent spec, for agents created alongside the team), " +
					"bind ({key, can_activate, depends_on, inputs, on_proceed}) to wire the team into the current flow. " +
					"name and id are interchangeable."},
			},
			Required: []string{"action", "spec"},
		},
		// The opt-in tools. Each is registered by internal/app only when its
		// settings section enables it, so an agent that does not declare it never
		// sees it either way; but registering without an entry here makes the tool
		// invisible with no symptom at all, which is exactly the failure this map
		// was warned about above. Mirrors Parameters() in image.go, judge.go and
		// speech.go — TestBuildToolSchemasCoversOptInTools keeps them in step.
		"Image": {
			Name: "Image", Type: "object",
			Description: "用配置的图像模型生成或编辑图片，返回保存路径。" +
				"生成的是文件，模型看不到画面内容；想看图用 Read 打开路径。",
			Properties: map[string]types.JSONProperty{
				"prompt":      {Type: "string", Description: "想要的画面或修改说明"},
				"action":      {Type: "string", Enum: []string{"generate", "edit"}, Description: "generate 生成新图（默认），edit 修改 source 指向的图片"},
				"source":      {Type: "string", Description: "action=edit 时的源图路径（相对工作区）"},
				"size":        {Type: "string", Description: "尺寸，如 1024x1024；默认取值见配置"},
				"quality":     {Type: "string", Enum: []string{"low", "medium", "high"}, Description: "low / medium / high，留空用服务商默认"},
				"output_path": {Type: "string", Description: "保存路径（相对工作区）；留空则写入 .agents/data/media/"},
			},
			Required: []string{"prompt"},
		},
		"Judge": {
			Name: "Judge", Type: "object",
			Description: "用配置的判定模型问一个能直接分支的结论（是/否、多选一、评分）。" +
				"它不生成解释，也改变不了下一个执行者是谁：需要流程分支时用 classify call + on_proceed.from_record。",
			Properties: map[string]types.JSONProperty{
				"state": {Type: "string", Description: "被判断的上下文：现象、证据、已知条件。判定模型只看这一段"},
				"questions": {Type: "array", Description: "要判定的问题，1 到 8 个。每项是 {id, type, instructions}：" +
					"id 是答案的键名（verdict_from 引用它），type 取 noul（是/否，默认）、choice（多选一，需 options）、" +
					"score（评分，需 levels 从低到高），instructions 说清要判什么、不要描述输出格式"},
				"verdict_from": {Type: "string", Description: "多个问题时指定用哪个问题的答案作为结论"},
			},
			Required: []string{"state", "questions"},
		},
		"Speech": {
			Name: "Speech", Type: "object",
			Description: "把文本合成语音并保存到工作区，返回音频文件路径。" +
				"生成的是文件，模型自己听不到内容；音频进上下文没有意义。",
			Properties: map[string]types.JSONProperty{
				"text":        {Type: "string", Description: "要合成的文本"},
				"voice":       {Type: "string", Description: "音色：openai 是名字（alloy/nova/…），elevenlabs 是 voice id；留空用配置里的"},
				"format":      {Type: "string", Description: "mp3 / wav / opus 等；留空用配置里的"},
				"speed":       {Type: "number", Description: "语速，0.25–4.0；留空用服务商默认"},
				"output_path": {Type: "string", Description: "保存路径（相对工作区）；留空写 .agents/data/media/"},
			},
			Required: []string{"text"},
		},
	}

	// Script is registered only when a describer is wired. The describer is what
	// carries the per-session catalog, so without it the tool would be an empty
	// promise: a code box with no list of callable tools.
	if t.scriptDescriber != nil {
		builtinSchemas[ScriptToolName] = types.JSONSchema{
			Name: ScriptToolName, Type: "object",
			Description: "Run a JavaScript program that calls this session's tools synchronously. " +
				"Intermediate results stay inside the program; only the returned value and console output come back. " +
				"Use it for batch work: scan many files, aggregate, filter, then return only the conclusion.",
			Properties: map[string]types.JSONProperty{
				"code": {Type: "string", Description: t.scriptDescriber(scriptVisibleTools(agent, t.deniedTools()))},
				"timeout_ms": {Type: "integer", Description: "Compute budget in milliseconds. Tool calls do not count against it. " +
					"Default 300000, max 1800000."},
			},
			Required: []string{"code"},
		}
	}

	// tools.direct narrows what is injected: a tool the definition moves into the
	// sandbox is still callable, just not from the conversation layer. Iterating
	// InjectedBuiltin() rather than Builtin() is what keeps the model from being
	// offered both a direct call and a program that reaches the same tool.
	toolNames := append([]string(nil), agent.Tools.InjectedBuiltin()...)
	sort.Strings(toolNames)
	seen := make(map[string]struct{}, len(toolNames))
	for _, toolName := range toolNames {
		if _, ok := seen[toolName]; ok {
			continue
		}
		seen[toolName] = struct{}{}
		// A withheld tool is skipped exactly like an unknown one: the model is
		// told nothing about it. The reason it was withheld is not added to the
		// schema — a schema has no place to carry it and the model cannot act
		// on it; the policy layer reports it if the model asks anyway.
		if _, hidden := withheld[toolName]; hidden {
			continue
		}
		if schema, ok := builtinSchemas[toolName]; ok {
			schemas = append(schemas, schema)
		}
	}
	// Keep visibility in step with execution: Collect is granted to any agent
	// that can Team or Spawn (see executeToolCalls), so the schema has to be
	// advertised too. Advertising without allowing was the original bug; here
	// the risk is the mirror image — allowing without advertising leaves the
	// model copying a call it never learned the parameters for.
	if _, teams := seen[TeamToolName]; teams {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	if _, spawns := seen["Spawn"]; spawns {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	// MCP tools are the second half of the same visibility contract as
	// builtinSchemas, and the reason it is stated again here: registering a
	// server and forgetting this loop has no symptom at all. The server
	// connects, tools/list succeeds, the executor can dispatch the tool — and
	// the model is never told the tool exists, so it never calls it. Every
	// test that exercises the adapter directly still passes, because the
	// adapter is genuinely wired; only the model's view is missing.
	//
	// Only names the agent declares are advertised, which is what tools.mcp
	// means: an agent that does not list a server's tools does not get them,
	// exactly as with builtin. Withheld names are dropped for the same reason
	// they are dropped above — a tool the policy layer will refuse has no
	// place in the schema.
	// Custom tools: registered and executable, but with no hand-written schema
	// entry, so the schema has to come from the Tool itself.
	if provider, ok := t.toolExecutor.(ToolSchemaProvider); ok && len(agent.Tools.Custom) > 0 {
		for _, toolName := range agent.Tools.Custom {
			if _, hidden := withheld[toolName]; hidden {
				continue
			}
			if _, dup := seen[toolName]; dup {
				continue
			}
			if schema, ok := provider.ToolSchema(toolName); ok && schema.Name != "" {
				seen[toolName] = struct{}{}
				schemas = append(schemas, schema)
			}
		}
	}
	mcpAdvertised := false
	if t.mcpTools != nil && len(agent.Tools.MCP) > 0 {
		for _, schema := range t.mcpTools.ToolSchemas(agent.Tools.MCP) {
			if schema.Name == "" {
				continue
			}
			if _, dup := seen[schema.Name]; dup {
				// A builtin already claimed the name; the builtin wins because
				// its Parameters() is the schema the executor validates
				// against.
				continue
			}
			if _, hidden := withheld[schema.Name]; hidden {
				continue
			}
			seen[schema.Name] = struct{}{}
			schemas = append(schemas, schema)
			mcpAdvertised = true
		}
	}
	// A long-running MCP call yields a task handle that the model collects with
	// Collect; the schema travels with the capability the same way it does for
	// Team and Spawn.
	if mcpAdvertised {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	// A Team may hand work only to the targets its Flow binding declares. That
	// is a property of where the Team sits in the Flow, not of its Agent
	// definition: the same Agent is granted different reach in different Flows.
	// Projecting it into the schema keeps the list in configuration instead of
	// in a prompt that goes stale.
	if identity := spawnIdentityFromContext(ctx); identity != nil && len(identity.req.AllowedTeams) > 0 {
		allowed := append([]string(nil), identity.req.AllowedTeams...)
		for index := range schemas {
			if schemas[index].Name != TeamToolName {
				continue
			}
			if param, ok := schemas[index].Properties["subagent_type"]; ok {
				param.Enum = allowed
				schemas[index].Properties["subagent_type"] = param
			}
		}
	}
	return schemas
}

// toolRequiresHumanAnswer reports whether a tool is listed in hitl.require.
func toolRequiresHumanAnswer(hitl *types.HITLConfig, tool string) bool {
	if hitl == nil {
		return false
	}
	for _, name := range hitl.Require {
		if name == tool {
			return true
		}
	}
	return false
}
