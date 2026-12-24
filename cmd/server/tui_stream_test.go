package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestTUIStreamEventProjection(t *testing.T) {
	base := map[string]any{
		"session_id":   "fs_test_session",
		"flow_turn_id": "ft_test_turn",
		"seq":          7,
		"team_id":      "dev",
		"call_id":      "call_1",
		"agent_id":     "coder",
		"round":        2,
	}

	assistant := map[string]any{
		"type": progressTypeAssistant,
		"content": []any{
			map[string]any{"type": "text", "text": "checking"},
			map[string]any{"type": "tool_use", "id": "t1", "name": "Bash"},
		},
	}
	for key, value := range base {
		assistant[key] = value
	}
	event, ok := tuiStreamEvent(assistant)
	require.True(t, ok)
	require.Equal(t, view.StreamEventAssistant, event.Type)
	require.Equal(t, "checking", event.Text)
	require.Equal(t, "dev", event.TeamID)
	require.Equal(t, 2, event.Round)
	require.Equal(t, int64(7), event.Seq)

	toolUse := map[string]any{
		"type":        progressTypeToolUse,
		"tool_use_id": "call_1/1/t1",
		"name":        "Bash",
		"input":       map[string]any{"command": "go test ./..."},
	}
	event, ok = tuiStreamEvent(toolUse)
	require.True(t, ok)
	require.Equal(t, view.StreamEventToolUse, event.Type)
	require.Equal(t, "Bash", event.ToolName)
	require.Contains(t, event.ToolInput, "go test")

	toolResult := map[string]any{
		"type":        progressTypeToolResult,
		"tool_use_id": "call_1/1/t1",
		"name":        "Bash",
		"content":     "exit status 2",
		"is_error":    true,
		"exit_code":   2,
	}
	event, ok = tuiStreamEvent(toolResult)
	require.True(t, ok)
	require.Equal(t, view.StreamEventToolResult, event.Type)
	require.True(t, event.ToolFailed)
	require.True(t, event.HasExit)
	require.Equal(t, 2, event.ExitCode)

	status := map[string]any{
		"type":         progressTypeStatus,
		"status":       string(types.SessionIdle),
		"reply":        "all done",
		"intermediate": true,
		"deliveries": []map[string]any{
			{"team_id": "dev", "message_id": "m1", "text": "fixed"},
		},
	}
	event, ok = tuiStreamEvent(status)
	require.True(t, ok)
	require.Equal(t, view.StreamEventStatus, event.Type)
	require.Equal(t, "all done", event.Reply)
	require.True(t, event.Intermediate)
	require.Len(t, event.Deliveries, 1)
	require.Equal(t, "fixed", event.Deliveries[0].Text)

	teamCompleted := map[string]any{
		"type":  progressTypeTeamTurnCompleted,
		"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
	}
	event, ok = tuiStreamEvent(teamCompleted)
	require.True(t, ok)
	require.Equal(t, 7, event.Usage.TotalTokens)
	require.Equal(t, 3, event.Usage.PromptTokens)
}

type streamTestRuntime struct {
	sessions     storage.SessionWriter
	sessionID    string
	emitted      chan view.StreamEvent
	cancelled    int
	approvals    []types.HITLResponse
	turnReply    string
	intermediate bool
}

func (r *streamTestRuntime) CreateSession(ctx context.Context, flowID string) (types.FlowSession, error) {
	r.sessionID = "fs_stream_test"
	session := types.FlowSession{ID: r.sessionID, FlowID: flowID, Status: types.SessionCreated}
	_, err := r.sessions.Append(ctx, r.sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: r.sessionID},
		Payload:     map[string]any{"session": session},
	})
	return session, err
}

func (r *streamTestRuntime) Start(ctx context.Context, req types.StartFlowRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}

func (r *streamTestRuntime) HandleInput(ctx context.Context, sessionID, input string) (types.FlowTurnResult, error) {
	_, err := r.sessions.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft_test_turn",
		},
		Payload: map[string]any{
			"reply":        r.turnReply,
			"intermediate": r.intermediate,
			"status":       types.SessionIdle,
		},
	})
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	// Wait until the frame reaches the subscriber so the assertion is not a
	// race against the pump goroutine.
	deadline := time.After(2 * time.Second)
waitStatus:
	for {
		select {
		case event := <-r.emitted:
			if event.Type == view.StreamEventStatus {
				break waitStatus
			}
		case <-deadline:
			break waitStatus
		}
	}
	return types.FlowTurnResult{
		Session:    types.FlowSession{ID: sessionID, Status: types.SessionIdle},
		Turn:       types.FlowTurn{ID: "ft_test_turn", FlowSessionID: sessionID},
		Reply:      r.turnReply,
		FinalReply: r.turnReply,
	}, nil
}

func (r *streamTestRuntime) Resume(ctx context.Context, sessionID, input string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}

func (r *streamTestRuntime) Cancel(ctx context.Context, sessionID string) error {
	r.cancelled++
	return nil
}

func (r *streamTestRuntime) Status(ctx context.Context, sessionID string) (types.FlowSession, error) {
	return types.FlowSession{ID: sessionID, Status: types.SessionIdle}, nil
}

func (r *streamTestRuntime) ResumeApprovalWithResponse(ctx context.Context, sessionID string, decision types.HITLResponse) (types.FlowTurnResult, error) {
	r.approvals = append(r.approvals, decision)
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID, Status: types.SessionIdle}}, nil
}

func TestSessionFlowRunnerRunStreamEmitsStatus(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	emitted := make(chan view.StreamEvent, 8)
	runtime := &streamTestRuntime{sessions: writer, emitted: emitted, turnReply: "all done"}
	runner := &sessionFlowRunner{runtime: runtime, flowID: "test-flow", sessions: writer}

	result, err := runner.RunStream(context.Background(), view.RunInput{Text: "hello"}, func(event view.StreamEvent) {
		emitted <- event
	})
	require.NoError(t, err)
	require.Equal(t, "fs_stream_test", runner.sessionID)
	require.Equal(t, "all done", result.FinalReply)
}

func TestSessionFlowRunnerCancelCallsRuntime(t *testing.T) {
	runtime := &streamTestRuntime{}
	runner := &sessionFlowRunner{runtime: runtime, sessionID: "fs_test_session"}
	require.NoError(t, runner.Cancel(context.Background()))
	require.Equal(t, 1, runtime.cancelled)
}

func TestSessionFlowRunnerApproveUsesAuditableRuntime(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	runtime := &streamTestRuntime{sessions: writer}
	runner := &sessionFlowRunner{runtime: runtime, sessions: writer, sessionID: "fs_test_session"}

	_, err := runner.Approve(context.Background(), "ap-1", false, func(view.StreamEvent) {})
	require.NoError(t, err)
	require.Len(t, runtime.approvals, 1)
	require.Equal(t, "ap-1", runtime.approvals[0].RequestID)
	require.False(t, runtime.approvals[0].Approved)
	require.Equal(t, "tui", runtime.approvals[0].Channel)
}
