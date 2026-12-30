package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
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
	transcripts types.AgentTranscriptStore
	taskRunner  *AsyncToolExecutor
	// toolPolicy is the policy governing this loop's tool calls. It is replaced
	// atomically (SetPermissions/SetToolPolicy) when settings.json's permissions
	// section is reloaded, so every read goes through currentToolPolicy (or the
	// per-turn copy pinned in the context by Run). permissionMode is set once at
	// startup (WithPermissions) and preserved across SetPermissions reloads:
	// permission_mode is cold configuration and needs a restart.
	toolPolicyMu   sync.RWMutex
	toolPolicy     ToolPolicy
	permissionMode types.PermissionMode
	contextPolicy  ContextPolicy
	sessionWriter  storage.SessionWriter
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
	// states backs the per-turn todo block: State is not injected into the
	// prompt, so without this the agent only sees its next_steps when it
	// remembers to call State(list). Optional: nil keeps the old behaviour.
	states *state.Store
}

// SetStateStore wires the Agent state store used to surface the unfinished
// todo list in each turn's prompt.
func (t *TurnLoop) SetStateStore(store *state.Store) {
	if t == nil {
		return
	}
	t.states = store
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
	// One policy for the whole turn: a permissions reload landing mid-turn must
	// change the next turn's decisions, not this turn's half-way through.
	ctx = withToolPolicy(ctx, t.currentToolPolicy())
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
	// Tools this runtime's permissions refuse are withheld from the agent.
	// Resolved once here, at the top of the turn, and then used by BOTH
	// enforcement points: the schema list below (so the model is never told
	// about the tool) and the policy layer (so a call that arrives anyway is
	// refused).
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
		if todoText := t.stateTodoBlock(ctx, agent); todoText != "" {
			contextBlocks = append(contextBlocks, types.ContextBlock{
				Kind: types.ContextBlockStateTodo, Text: todoText, Source: "harness",
				Stability: types.ContextStabilityDynamic, Placement: types.ContextPlacementUser,
				Priority: 75, Compressible: false,
			})
		}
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
	progressNoticeSent := false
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
			images := toolResultImages(approvedResult)
			if len(images) > 0 && !t.modelAcceptsImages(agent.Model) {
				content = degradedToolResultContent(content, len(images))
				images = nil
			}
			if addErr := contextManager.AddMessageContext(ctx, types.Message{
				Role: "tool", ToolCallID: pending.ToolCallID, Content: content,
			}); addErr != nil {
				return nil, addErr
			}
			if addErr := appendToolResultImageMessage(ctx, contextManager, pending.ToolName, images); addErr != nil {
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
			var images []types.MediaAttachment
			if task.Result != nil {
				content = toolResultContent(task.Result)
				images = toolResultImages(task.Result)
			}
			if len(images) > 0 && !t.modelAcceptsImages(agent.Model) {
				content = degradedToolResultContent(content, len(images))
				images = nil
			}
			if addErr := contextManager.AddMessageContext(ctx, types.Message{
				Role: "tool", ToolCallID: checkpoint.PendingTool.ToolCallID, Content: content,
			}); addErr != nil {
				return nil, addErr
			}
			if addErr := appendToolResultImageMessage(ctx, contextManager, checkpoint.PendingTool.ToolName, images); addErr != nil {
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
				fields := map[string]any{}
				if task.Result != nil {
					fields = toolResultEventFields(task.Result)
				}
				fields["round"] = startRound
				fields["tool_name"] = checkpoint.PendingTool.ToolName
				fields["tool_call_id"] = checkpoint.PendingTool.ToolCallID
				t.emitAgentEvent(ctx, req, startRound, types.EventToolCallCompleted, fields)
			} else {
				fields := toolFailureEventFields(task.Result, task.Error)
				fields["round"] = startRound
				fields["tool_name"] = checkpoint.PendingTool.ToolName
				fields["tool_call_id"] = checkpoint.PendingTool.ToolCallID
				t.emitAgentEvent(ctx, req, startRound, types.EventToolCallFailed, fields)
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
	// Restored or replayed conversations follow the current model's image
	// policy: a model that cannot see images keeps none, and the history cap
	// also applies to images that were loaded rather than appended this turn.
	contextManager.SanitizeImages(t.modelAcceptsImages(agent.Model), DefaultMaxContextImages)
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
			if statusMessage := contextManager.ContextStatusMessage(); statusMessage != nil {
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
		totalUsage.Accumulate(resp.Usage)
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

		// A structured answer filled in through the submit tool carries the
		// same fields a JSON reply would: materialise it as the text the
		// structured path validates, so routing, retry budget and recording
		// stay in one place.
		if text, ok := structuredSubmitText(agent.Structured, resp.ToolCalls); ok {
			resp.Text = text
			resp.ToolCalls = nil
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
				// A response may carry at most one async tool call: async_tools
				// run as a durable task and the checkpoint holds a single
				// pending TaskID, so a second call in the same response would
				// be dropped. Say the limit so the model retries one call at
				// a time instead of repeating the same batch.
				err := errors.New("at most 1 async tool call per response is allowed: async_tools run as a durable task with a single pending TaskID, so send the async tool call alone in this response and issue the other calls in the next turn")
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
		var pendingImages []pendingToolImages
		var pendingNotices []string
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
			images := toolResultImages(toolResult)
			if len(images) > 0 && !t.modelAcceptsImages(modelConfig) {
				content = degradedToolResultContent(content, len(images))
				images = nil
			}
			if addErr := contextManager.AddMessageContext(ctx, types.Message{Role: "tool", ToolCallID: call.ID, Content: content}); addErr != nil {
				t.emitErrorHook(ctx, agent, req, round, addErr)
				return nil, addErr
			}
			if len(images) > 0 {
				pendingImages = append(pendingImages, pendingToolImages{toolName: call.Name, images: images})
			}
			if failureNotice != "" {
				pendingNotices = append(pendingNotices, failureNotice)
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
					pendingNotices = append(pendingNotices, repeatedReadNotice(call, readCap))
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
				if addErr := appendPendingToolImages(ctx, contextManager, pendingImages); addErr != nil {
					return nil, addErr
				}
				if addErr := appendPendingToolNotices(ctx, contextManager, pendingNotices); addErr != nil {
					return nil, addErr
				}
				return t.resultWithCheckpoint(ctx, agent, req, contextManager, budget, totalUsage, round+1, resp.Text, workspaceOps, toolCalls, types.TurnFailed, budgetErr, nil), nil
			}
		}
		if addErr := appendPendingToolImages(ctx, contextManager, pendingImages); addErr != nil {
			t.emitErrorHook(ctx, agent, req, round, addErr)
			return nil, addErr
		}
		if addErr := appendPendingToolNotices(ctx, contextManager, pendingNotices); addErr != nil {
			t.emitErrorHook(ctx, agent, req, round, addErr)
			return nil, addErr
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
			progressNoticeSent = false
		} else {
			noProgressRounds++
		}
		if !progressNoticeSent && noProgressRounds >= progressStallNoticeRounds {
			progressNoticeSent = true
			if addErr := appendPendingToolNotices(ctx, contextManager, []string{progressStallNotice(noProgressRounds)}); addErr != nil {
				t.emitErrorHook(ctx, agent, req, round, addErr)
				return nil, addErr
			}
			logging.Info("agent progress stalled", map[string]any{
				"flow_session_id":    req.FlowSessionID,
				"flow_turn_id":       req.FlowTurnID,
				"team_id":            req.TeamID,
				"call_id":            req.CallID,
				"round":              round,
				"no_progress_rounds": noProgressRounds,
			})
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
