package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
