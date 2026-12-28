package team

import (
	"context"
	"fmt"
	"time"

	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func spawnEventPayload(payload map[string]any, spawn *agentstore.SpawnedCallSpec) map[string]any {
	if spawn == nil {
		return payload
	}
	payload["spawn"] = map[string]any{
		"agent":          spawn.AgentID,
		"key":            spawn.Key,
		"parent_call_id": spawn.ParentCallID,
	}
	return payload
}

func (r *Runtime) appendCallStarted(ctx context.Context, req types.CallRequest, spawn *agentstore.SpawnedCallSpec, wait callWait) error {
	if r.sessions == nil {
		return nil
	}
	eventType := types.EventCommandTurnStarted
	switch req.Call.Type {
	case types.CallAgent:
		eventType = types.EventAgentTurnStarted
	case types.CallWebhook:
		eventType = types.EventWebhookTurnStarted
	}
	if req.Call.Type == types.CallAgent {
		agentSession := types.AgentSession{
			ID:            fmt.Sprintf("%s:%s", req.TeamSession.ID, req.Call.ID),
			TeamSessionID: req.TeamSession.ID,
			CallID:        req.Call.ID,
			AgentID:       req.Call.AgentID,
			Status:        types.SessionRunning,
			CreatedAt:     req.TeamSession.CreatedAt,
			UpdatedAt:     time.Now().UTC(),
		}
		if _, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventAgentSessionCreated,
				FlowSessionID: req.FlowSession.ID,
				FlowTurnID:    req.FlowTurn.ID,
				TeamSessionID: req.TeamSession.ID,
				TeamTurnID:    req.TeamTurn.ID,
				TeamID:        req.TeamTurn.TeamID,
				CallID:        req.Call.ID,
				CallTurnID:    req.CallTurnID,
				CallType:      req.Call.Type,
				Attempt:       req.Attempt,
				RecoveryOf:    req.RecoveryOf,
			},
			Payload: map[string]any{"agent_session": agentSession},
		}); err != nil {
			return err
		}
	}
	_, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: req.FlowSession.ID,
			FlowTurnID:    req.FlowTurn.ID,
			TeamSessionID: req.TeamSession.ID,
			TeamTurnID:    req.TeamTurn.ID,
			TeamID:        req.TeamTurn.TeamID,
			CallID:        req.Call.ID,
			CallTurnID:    req.CallTurnID,
			CallType:      req.Call.Type,
			Attempt:       req.Attempt,
			RecoveryOf:    req.RecoveryOf,
		},
		Payload: spawnEventPayload(map[string]any{
			"call":  req.Call,
			"input": req.Input,
			"wait":  wait,
		}, spawn),
	})
	return err
}

func (r *Runtime) appendCallCompleted(ctx context.Context, req types.CallRequest, result types.CallResult, spawn *agentstore.SpawnedCallSpec) error {
	if r.sessions == nil {
		return nil
	}
	ctx, cancel := terminalWriteContext(ctx)
	defer cancel()
	eventType := types.EventCommandTurnCompleted
	switch req.Call.Type {
	case types.CallAgent:
		eventType = types.EventAgentTurnCompleted
	case types.CallWebhook:
		eventType = types.EventWebhookTurnCompleted
	}
	if _, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: req.FlowSession.ID,
			FlowTurnID:    req.FlowTurn.ID,
			TeamSessionID: req.TeamSession.ID,
			TeamTurnID:    req.TeamTurn.ID,
			TeamID:        req.TeamTurn.TeamID,
			CallID:        req.Call.ID,
			CallTurnID:    req.CallTurnID,
			CallType:      req.Call.Type,
			// Attempt/RecoveryOf identify which execution of this call the
			// event belongs to. Without them a retried call emits completed
			// events indistinguishable from a different call's, and any
			// consumer summing usage over the event stream double counts.
			Attempt:    req.Attempt,
			RecoveryOf: req.RecoveryOf,
		},
		Payload: spawnEventPayload(map[string]any{"call_result": result}, spawn),
	}); err != nil {
		return err
	}
	if result.Approval != nil {
		_, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventApprovalResolved,
				FlowSessionID: req.FlowSession.ID,
				FlowTurnID:    req.FlowTurn.ID,
				TeamSessionID: req.TeamSession.ID,
				TeamTurnID:    req.TeamTurn.ID,
				TeamID:        req.TeamTurn.TeamID,
				CallID:        req.Call.ID,
				CallTurnID:    req.CallTurnID,
				CallType:      req.Call.Type,
				Attempt:       req.Attempt,
				RecoveryOf:    req.RecoveryOf,
			},
			Payload: map[string]any{"approval": result.Approval},
		})
		if err != nil {
			return err
		}
	}
	return r.appendAgentSessionUpdated(ctx, req, result.Status)
}

func (r *Runtime) appendCallWaiting(ctx context.Context, req types.CallRequest, result types.CallResult, spawn *agentstore.SpawnedCallSpec) error {
	if r.sessions == nil {
		return nil
	}
	ctx, cancel := terminalWriteContext(ctx)
	defer cancel()
	if req.Call.Type != types.CallAgent {
		return r.appendCallCompleted(ctx, req, result, spawn)
	}
	eventType := types.EventAgentTurnWaitingInput
	switch result.Status {
	case types.TurnWaitingTool:
		eventType = types.EventAgentTurnWaitingTool
	case types.TurnWaitingApproval:
		eventType = types.EventAgentTurnWaitingApproval
	}
	if _, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: req.FlowSession.ID,
			FlowTurnID:    req.FlowTurn.ID,
			TeamSessionID: req.TeamSession.ID,
			TeamTurnID:    req.TeamTurn.ID,
			TeamID:        req.TeamTurn.TeamID,
			CallID:        req.Call.ID,
			CallTurnID:    req.CallTurnID,
			CallType:      req.Call.Type,
			Attempt:       req.Attempt,
			RecoveryOf:    req.RecoveryOf,
		},
		Payload: spawnEventPayload(map[string]any{
			"call_result":   result,
			"checkpoint_id": result.CheckpointID,
			"task_id":       result.TaskID,
		}, spawn),
	}); err != nil {
		return err
	}
	if result.PendingApproval != nil {
		_, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventApprovalRequested,
				FlowSessionID: req.FlowSession.ID,
				FlowTurnID:    req.FlowTurn.ID,
				TeamSessionID: req.TeamSession.ID,
				TeamTurnID:    req.TeamTurn.ID,
				TeamID:        req.TeamTurn.TeamID,
				CallID:        req.Call.ID,
				CallTurnID:    req.CallTurnID,
				CallType:      req.Call.Type,
				Attempt:       req.Attempt,
				RecoveryOf:    req.RecoveryOf,
			},
			Payload: map[string]any{"approval": result.PendingApproval},
		})
		if err != nil {
			return err
		}
	}
	return r.appendAgentSessionUpdated(ctx, req, result.Status)
}

func (r *Runtime) appendAgentSessionUpdated(
	ctx context.Context,
	req types.CallRequest,
	status types.TurnStatus,
) error {
	if r.sessions == nil || req.Call.Type != types.CallAgent {
		return nil
	}
	agentStatus := sessionStatusForCall(status)
	agentSession := types.AgentSession{
		ID:            fmt.Sprintf("%s:%s", req.TeamSession.ID, req.Call.ID),
		TeamSessionID: req.TeamSession.ID,
		CallID:        req.Call.ID,
		AgentID:       req.Call.AgentID,
		Status:        agentStatus,
		CreatedAt:     req.TeamSession.CreatedAt,
		UpdatedAt:     time.Now().UTC(),
	}
	_, err := r.sessions.Append(ctx, req.FlowSession.ID, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentSessionUpdated,
			FlowSessionID: req.FlowSession.ID,
			FlowTurnID:    req.FlowTurn.ID,
			TeamSessionID: req.TeamSession.ID,
			TeamTurnID:    req.TeamTurn.ID,
			TeamID:        req.TeamTurn.TeamID,
			CallID:        req.Call.ID,
			CallTurnID:    req.CallTurnID,
			CallType:      req.Call.Type,
			Attempt:       req.Attempt,
			RecoveryOf:    req.RecoveryOf,
		},
		Payload: map[string]any{"agent_session": agentSession},
	})
	return err
}

func sessionStatusForCall(status types.TurnStatus) types.SessionStatus {
	switch status {
	case types.TurnWaitingInput:
		return types.SessionIdle
	case types.TurnWaitingTool:
		return types.SessionWaitingTool
	case types.TurnWaitingApproval:
		return types.SessionWaitingApproval
	case types.TurnCompleted:
		return types.SessionCompleted
	case types.TurnCancelled:
		return types.SessionCancelled
	case types.TurnFailed:
		return types.SessionFailed
	default:
		return types.SessionRunning
	}
}
