package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
	if len(result.Media) > 0 {
		fields["media"] = mediaEventRefs(result.Media)
	}
	return fields
}

// appendPendingToolNotices adds the guard notices a tool batch produced after
// every tool result of that batch is in the conversation. Interleaving a notice
// between tool results breaks the tool_calls pairing strict providers enforce:
// repairToolCallPairing then replaces the later results with an interrupted
// placeholder and drops them from the request.
func appendPendingToolNotices(ctx context.Context, cm *MessageContextManager, notices []string) error {
	for _, notice := range notices {
		if strings.TrimSpace(notice) == "" {
			continue
		}
		if err := cm.AddMessageContext(ctx, types.Message{Role: "user", Content: notice}); err != nil {
			return err
		}
	}
	return nil
}

// mediaEventRef is the session-event form of one media attachment: references
// only, because the bytes stay in the media store and a session log must not
// carry them.
type mediaEventRef struct {
	ID         string `json:"id,omitempty"`
	Kind       string `json:"kind,omitempty"`
	MIMEType   string `json:"mime_type,omitempty"`
	StorageRef string `json:"storage_ref,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

func mediaEventRefs(media []types.MediaAttachment) []mediaEventRef {
	refs := make([]mediaEventRef, 0, len(media))
	for _, item := range media {
		refs = append(refs, mediaEventRef{
			ID:         item.ID,
			Kind:       item.Kind,
			MIMEType:   item.MIMEType,
			StorageRef: item.StorageRef,
			SizeBytes:  item.SizeBytes,
			SHA256:     item.SHA256,
		})
	}
	return refs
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
