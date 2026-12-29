package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// RunStream subscribes to the session's event stream for the duration of a turn
// and hands each display frame to emit. A turn that only dispatched work keeps
// the subscription open until the background finishes, so its answer and
// deliveries reach the caller as well.
func (r *sessionFlowRunner) RunStream(ctx context.Context, in view.RunInput, emit func(view.StreamEvent)) (*view.FlowResult, error) {
	if err := r.ensureSession(ctx); err != nil {
		return nil, err
	}
	pump := r.startStreamPump(ctx, emit)
	result, err := r.executeTurn(ctx, in)
	if err != nil {
		if pump != nil {
			pump.Stop()
		}
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.finishStream(ctx, pump, result)
}

// Approve answers a pending approval and streams the resumed turn the same way
// RunStream does.
func (r *sessionFlowRunner) Approve(ctx context.Context, approvalID string, approved bool, emit func(view.StreamEvent)) (*view.FlowResult, error) {
	if strings.TrimSpace(r.sessionID) == "" {
		return nil, errors.New("no session to answer an approval in")
	}
	if strings.TrimSpace(approvalID) == "" {
		return nil, errors.New("approval id is required")
	}
	pump := r.startStreamPump(ctx, emit)
	reason := ""
	if !approved {
		reason = "denied in the terminal"
	}
	var (
		result types.FlowTurnResult
		err    error
	)
	if auditable, ok := r.runtime.(types.AuditableApprovalFlowRuntime); ok {
		result, err = auditable.ResumeApprovalWithResponse(ctx, r.sessionID, types.HITLResponse{
			RequestID: approvalID,
			Approved:  approved,
			Reason:    reason,
			Channel:   "tui",
		})
	} else if approval, ok := r.runtime.(types.ApprovalFlowRuntime); ok {
		result, err = approval.ResumeApproval(ctx, r.sessionID, approvalID, approved, reason)
	} else {
		err = errors.New("approval resume is not configured")
	}
	if err != nil {
		if pump != nil {
			pump.Stop()
		}
		return nil, err
	}
	return r.finishStream(ctx, pump, result)
}

// Cancel stops what the session currently runs: the turn in flight, the Teams
// this process dispatched for it and the durable Tool tasks it still owns.
func (r *sessionFlowRunner) Cancel(ctx context.Context) error {
	if strings.TrimSpace(r.sessionID) == "" {
		return nil
	}
	return r.runtime.Cancel(ctx, r.sessionID)
}

func (r *sessionFlowRunner) ensureSession(ctx context.Context) error {
	if strings.TrimSpace(r.sessionID) != "" {
		return nil
	}
	creator, ok := r.runtime.(types.SessionCreator)
	if !ok {
		return errors.New("this runtime cannot open a session for streaming")
	}
	session, err := creator.CreateSession(ctx, r.flowID)
	if err != nil {
		return err
	}
	r.sessionID = session.ID
	return nil
}

func (r *sessionFlowRunner) executeTurn(ctx context.Context, in view.RunInput) (types.FlowTurnResult, error) {
	user := types.UserInput{
		Text:        in.Text,
		Team:        in.Target,
		TaskKey:     in.TaskKey,
		NewInstance: in.NewInstance,
		Blocks:      attachmentBlocks(in.Text, in.Attach),
	}
	if targeted, ok := r.runtime.(types.TargetedFlowRuntime); ok {
		return targeted.HandleUserInput(ctx, r.sessionID, user)
	}
	if user.Team != "" || user.TaskKey != "" || user.NewInstance {
		return types.FlowTurnResult{}, errors.New("runtime cannot start a turn at a named team")
	}
	return r.runtime.HandleInput(ctx, r.sessionID, in.Text)
}

func (r *sessionFlowRunner) finishStream(ctx context.Context, pump *eventPump, result types.FlowTurnResult) (*view.FlowResult, error) {
	if result.Turn.Intermediate && pump != nil {
		// waitForIdle bounds the wait by absence of progress, never by total
		// time: a background Team may legitimately run for hours.
		pump.waitForIdle(ctx, result.Session.ID, 0)
	}
	if pump != nil {
		pump.Stop()
	}
	return r.projectTurn(result)
}

func (r *sessionFlowRunner) startStreamPump(ctx context.Context, emit func(view.StreamEvent)) *eventPump {
	return r.startStreamPumpFrom(ctx, -1, emit)
}

func (r *sessionFlowRunner) startStreamPumpFrom(ctx context.Context, afterSeq int64, emit func(view.StreamEvent)) *eventPump {
	if r.sessions == nil || strings.TrimSpace(r.sessionID) == "" {
		return nil
	}
	after := afterSeq
	if after < 0 {
		after = 0
		if replay, err := r.sessions.Replay(ctx, r.sessionID); err == nil {
			after = replay.LastSeq
		}
	}
	pump := startEventPump(ctx, r.sessions, r.sessionID, "", after, func(params map[string]any) error {
		if event, ok := tuiStreamEvent(params); ok {
			emit(event)
		}
		return nil
	})
	if pending, ok := r.runtime.(types.PendingWorkRuntime); ok {
		pump.busy = pending.HasPendingTeamWork
	}
	return pump
}

// tuiStreamEvent projects one progress frame into the TUI's display event.
func tuiStreamEvent(params map[string]any) (view.StreamEvent, bool) {
	eventType := payloadString(params, "type")
	if eventType == "" {
		return view.StreamEvent{}, false
	}
	event := view.StreamEvent{
		Type:       eventType,
		SessionID:  payloadString(params, "session_id"),
		FlowTurnID: payloadString(params, "flow_turn_id"),
		TeamID:     payloadString(params, "team_id"),
		CallID:     payloadString(params, "call_id"),
		AgentID:    payloadString(params, "agent_id"),
		CallType:   payloadString(params, "call_type"),
	}
	if seq, ok := payloadInt(params, "seq"); ok {
		event.Seq = int64(seq)
	}
	if round, ok := payloadInt(params, "round"); ok {
		event.Round = round
	}
	switch eventType {
	case progressTypeAssistant:
		event.Text = assistantFrameText(params["content"])
	case progressTypeToolUse:
		event.ToolCallID = payloadString(params, "tool_use_id")
		event.ToolName = payloadString(params, "name")
		event.ToolInput = toolInputSummary(params["input"])
	case progressTypeToolResult:
		event.ToolCallID = payloadString(params, "tool_use_id")
		event.ToolName = payloadString(params, "name")
		event.ToolResult = payloadString(params, "content")
		event.ToolFailed, _ = params["is_error"].(bool)
		if code, ok := payloadInt(params, "exit_code"); ok {
			event.ExitCode = code
			event.HasExit = true
		}
	case progressTypeStatus:
		event.Status = payloadString(params, "status")
		event.Reply = payloadString(params, "reply")
		event.Team = payloadString(params, "team")
		event.Intermediate, _ = params["intermediate"].(bool)
		event.Deliveries = streamDeliveries(params["deliveries"])
	case progressTypeTeamTurnCompleted, progressTypeCallCompleted:
		event.Usage = usageFromAny(params["usage"])
	}
	return event, true
}

func assistantFrameText(value any) string {
	blocks, ok := value.([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if blockType, _ := block["type"].(string); blockType != "text" {
			continue
		}
		if text, _ := block["text"].(string); strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

func toolInputSummary(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return collapseToLine(text)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return collapseToLine(string(encoded))
}

func collapseToLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	const limit = 120
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut] + "…"
}

func streamDeliveries(value any) []view.StreamDelivery {
	var deliveries []view.StreamDelivery
	appendItem := func(teamID, messageID, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		deliveries = append(deliveries, view.StreamDelivery{TeamID: teamID, MessageID: messageID, Text: text})
	}
	switch typed := value.(type) {
	case []types.UserDelivery:
		for _, delivery := range typed {
			appendItem(delivery.TeamID, delivery.MessageID, delivery.Text)
		}
	case []map[string]any:
		for _, item := range typed {
			appendItem(payloadString(item, "team_id"), payloadString(item, "message_id"), payloadString(item, "text"))
		}
	case []any:
		for _, raw := range typed {
			if item, ok := raw.(map[string]any); ok {
				appendItem(payloadString(item, "team_id"), payloadString(item, "message_id"), payloadString(item, "text"))
			}
		}
	}
	return deliveries
}

func usageFromAny(value any) types.TokenUsage {
	switch typed := value.(type) {
	case types.TokenUsage:
		return typed
	case map[string]any:
		reported := cacheReportedFromMap(typed)
		return types.TokenUsage{
			PromptTokens:             usageField(typed, "prompt_tokens", "PromptTokens"),
			CompletionTokens:         usageField(typed, "completion_tokens", "CompletionTokens"),
			ReasoningTokens:          usageField(typed, "reasoning_tokens", "ReasoningTokens"),
			TotalTokens:              usageField(typed, "total_tokens", "TotalTokens"),
			PromptCacheHitTokens:     usageField(typed, "prompt_cache_hit_tokens", "PromptCacheHitTokens"),
			PromptCacheMissTokens:    usageField(typed, "prompt_cache_miss_tokens", "PromptCacheMissTokens"),
			CacheReadInputTokens:     usageField(typed, "cache_read_input_tokens", "CacheReadInputTokens"),
			CacheCreationInputTokens: usageField(typed, "cache_creation_input_tokens", "CacheCreationInputTokens"),
			CacheReported:            reported,
		}
	}
	return types.TokenUsage{}
}

// cacheReportedFromMap applies the same rule as TokenUsage.CacheHitRate:
// either the explicit flag or a non-zero cache counter marks the report as
// reported. Both wire spellings are accepted because the payload is decoded
// from JSON (camelCase) or handed over as a Go map (exported names).
func cacheReportedFromMap(values map[string]any) bool {
	for _, key := range []string{"cache_reported", "CacheReported"} {
		if flag, ok := values[key].(bool); ok && flag {
			return true
		}
	}
	return usageField(values, "prompt_cache_hit_tokens", "PromptCacheHitTokens") > 0 ||
		usageField(values, "cache_read_input_tokens", "CacheReadInputTokens") > 0 ||
		usageField(values, "cache_creation_input_tokens", "CacheCreationInputTokens") > 0
}

func usageField(values map[string]any, keys ...string) int {
	for _, key := range keys {
		if n, ok := payloadInt(values, key); ok {
			return n
		}
	}
	return 0
}
