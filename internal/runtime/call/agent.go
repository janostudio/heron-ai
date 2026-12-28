package call

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// AgentRunner is the V1 Agent execution seam.
type AgentRunner interface {
	Run(ctx context.Context, agent types.AgentConfig, req types.AgentRequest) (*types.AgentResult, error)
}

type AgentExecutor struct {
	runner AgentRunner
}

func NewAgentExecutor(runner AgentRunner) *AgentExecutor {
	return &AgentExecutor{runner: runner}
}

func (e *AgentExecutor) Type() types.CallType {
	return types.CallAgent
}

func (e *AgentExecutor) Execute(ctx context.Context, req types.CallRequest) (types.CallResult, error) {
	if e.runner == nil {
		return types.CallResult{Status: types.TurnFailed, Error: "agent runner is nil"}, fmt.Errorf("agent runner is nil")
	}
	if req.AgentDefinition == nil {
		return types.CallResult{Status: types.TurnFailed, Error: "agent definition is required"}, fmt.Errorf("agent definition is required for call %q", req.Call.ID)
	}

	// agent call 不设任何墙钟上限：耗时由任务决定，不是函数调用的固定成本。
	// 需要停止的判据是"有没有进展"（循环守卫）与"单次调用是否挂死"（传输/工具超时）。
	execCtx := ctx
	if execCtx == nil {
		execCtx = context.Background()
	}

	// Spawned children publishing with deliver=downstream write into this
	// collector; the records are attached to this call's result below so
	// downstream consumers aggregate them like any same-name record.
	spawnCollector := agentstore.NewRecordCollector(req.Call.Output.Record, types.ProducerRef{
		FlowSessionID: req.FlowSession.ID,
		FlowTurnID:    req.FlowTurn.ID,
		TeamID:        req.TeamTurn.TeamID,
		TeamTurnID:    req.TeamTurn.ID,
		CallID:        req.Call.ID,
		CallTurnID:    callTurnID(req),
		TeamSessionID: req.TeamSession.ID,
		TaskContextID: taskContextOf(req.TeamSession),
	})
	execCtx = agentstore.WithRecordCollector(execCtx, spawnCollector)

	result, err := e.runner.Run(execCtx, *req.AgentDefinition, types.AgentRequest{
		FlowSessionID:      req.FlowSession.ID,
		FlowTurnID:         req.FlowTurn.ID,
		TeamID:             req.TeamTurn.TeamID,
		TeamSessionID:      req.TeamSession.ID,
		TeamTurnID:         req.TeamTurn.ID,
		CallID:             req.Call.ID,
		CallTurnID:         req.CallTurnID,
		AgentID:            req.Call.AgentID,
		AgentTurnID:        agentTurnID(req),
		Attempt:            req.Attempt,
		FreshContext:       truthyParam(req.DispatchParams, "fresh_context"),
		RecoveryOf:         req.RecoveryOf,
		ResumeCheckpointID: req.ResumeCheckpointID,
		ResumeTaskID:       req.ResumeTaskID,
		ResumeApprovalID:   req.ResumeApprovalID,
		ResumeApproval:     req.ResumeApproval,
		ContextBlocks:      req.ContextBlocks,
		Variables:          req.Variables,
		MaxAgentRounds:     req.Limits.WithDefaults().MaxAgentRounds,
		MaxParallelTools:   req.Limits.WithDefaults().MaxParallel,
		StateConfig:        req.StateConfig,
		AllowedTeams:       req.AllowedTeams,
		Steering:           req.Steering,
		ConditionalRules:   req.ConditionalRules,
	})
	if err != nil {
		logging.ErrorUnlessCancelled(err, "agent executor failed", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.TeamTurn.TeamID,
			"call_id":         req.Call.ID,
			"agent_id":        req.Call.AgentID,
		})
		return types.CallResult{Status: types.TurnFailed, Error: err.Error()}, err
	}
	if result == nil {
		logging.Error("agent runner returned nil result", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.TeamTurn.TeamID,
			"call_id":         req.Call.ID,
			"agent_id":        req.Call.AgentID,
			"error":           fmt.Sprintf("agent %q returned nil result", req.Call.ID),
		})
		return types.CallResult{Status: types.TurnFailed, Error: "agent runner returned nil result"}, fmt.Errorf("agent %q returned nil result", req.Call.ID)
	}

	callResult := types.CallResult{
		Status:          result.Status,
		Reply:           result.Reply,
		CallTurnID:      agentTurnID(req),
		AgentID:         req.Call.AgentID,
		Usage:           result.Usage,
		Requests:        result.Requests,
		WorkspaceOps:    result.WorkspaceOps,
		ToolCalls:       result.ToolCalls,
		Next:            result.Next,
		Checkpoint:      result.Checkpoint,
		TaskID:          result.TaskID,
		PendingInput:    result.PendingInput,
		PendingApproval: result.PendingApproval,
		Approval:        result.Approval,
	}
	if callResult.Status == "" {
		callResult.Status = types.TurnCompleted
	}
	if result.Checkpoint != nil {
		callResult.CheckpointID = result.Checkpoint.ID
	}
	if result.Error != "" {
		callResult.Status = types.TurnFailed
		callResult.Error = result.Error
	}
	if recordName := req.Call.Output.Record; recordName != "" {
		// The agent's structured output (which the agent declares via its
		// schema) is flattened onto the record data so downstream calls can
		// reference the declared fields directly, e.g.
		// ${records.X.Data.candidates}. Wrapping it under a "parsed" key
		// would force every consumer to know about that engine-side shell.
		data := map[string]any{}
		if parsed, ok := result.Parsed.(map[string]any); ok {
			for k, v := range parsed {
				data[k] = v
			}
		}
		// reply is the raw model text; only set it when the agent did not
		// declare a field of the same name (an explicit schema declaration
		// is the stronger contract).
		if _, declared := data["reply"]; !declared {
			data["reply"] = result.Reply
		}
		summary := recordSummary(result.Reply)
		if summary == "" {
			if reply, ok := data["reply"].(string); ok {
				summary = recordSummary(reply)
			}
		}
		callResult.Records = []types.SharedRecord{newCallRecord(
			req,
			recordName,
			"agent_result",
			summary,
			data,
		)}
		callResult.Records[0].Basis = basisFromWorkspaceOps(result.WorkspaceOps)
	}
	// Records published by spawned children (deliver=downstream) share the
	// call's output.record name; one call publishing several records is
	// already supported by the team record selection.
	callResult.Records = append(callResult.Records, spawnCollector.Records()...)
	return callResult, nil
}

func agentTurnID(req types.CallRequest) string {
	if req.AgentTurnID != "" {
		return req.AgentTurnID
	}
	return req.CallTurnID
}

func basisFromWorkspaceOps(operations []types.WorkspaceOperation) []types.BasisRef {
	basis := make([]types.BasisRef, 0, len(operations))
	for _, operation := range operations {
		if operation.Kind != "read" || operation.Path == "" {
			continue
		}
		basis = append(basis, types.BasisRef{
			Kind:             "workspace_file",
			Path:             operation.Path,
			Revision:         operation.Revision,
			Lines:            operation.Lines,
			Excerpt:          operation.Excerpt,
			SourceTurnID:     operation.TurnID,
			SourceToolCallID: operation.OperationID,
		})
	}
	return basis
}

// taskContextOf is the task context a record produced by this session belongs
// to. Only isolated instances are isolated: a shared session is the
// coordination layer, so its output stays readable session-wide even when the
// turn was woken by a task.
func taskContextOf(session types.TeamSession) string {
	if session.IsIsolated() {
		return session.TaskContextID
	}
	return ""
}

func newCallRecord(req types.CallRequest, name, kind, summary string, data map[string]any) types.SharedRecord {
	return types.SharedRecord{
		RecordID: fmt.Sprintf("%s-%d", req.Call.ID, time.Now().UnixNano()),
		Kind:     kind,
		Name:     name,
		Scope:    types.RecordScopeTeam,
		Producer: types.ProducerRef{
			FlowSessionID: req.FlowSession.ID,
			FlowTurnID:    req.FlowTurn.ID,
			TeamID:        req.TeamTurn.TeamID,
			TeamTurnID:    req.TeamTurn.ID,
			CallID:        req.Call.ID,
			CallTurnID:    req.CallTurnID,
			TeamSessionID: req.TeamSession.ID,
			TaskContextID: taskContextOf(req.TeamSession),
		},
		Summary:   summary,
		Data:      data,
		Status:    types.RecordActive,
		Revision:  1,
		CreatedAt: time.Now().UTC(),
	}
}

// truthyParam reads a flag out of the dispatch params: absent or any other
// spelling leaves it off, so a typo cannot silently reset a conversation.
func truthyParam(params map[string]string, key string) bool {
	switch strings.ToLower(strings.TrimSpace(params[key])) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
