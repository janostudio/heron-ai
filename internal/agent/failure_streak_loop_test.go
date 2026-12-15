package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type refusingToolExecutor struct{}

func (e *refusingToolExecutor) Execute(_ context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	return &types.ToolResult{
		Success:    false,
		Error:      "step refused: policy denies this command",
		Refused:    true,
		ErrorClass: types.ToolErrorPermission,
	}, nil
}

func refusingCall(id string) types.ToolCall {
	return types.ToolCall{ID: id, Name: "Bash", Arguments: map[string]any{"command": "go test ./..."}}
}

func failureGuardAgent(maxRounds int) types.AgentConfig {
	return types.AgentConfig{
		Model: types.ModelConfig{Model: "test-model"},
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		Loop: types.LoopConfig{
			MaxRounds: maxRounds,
			Stuck: types.StuckConfig{
				MaxSameToolCalls:    20,
				MaxNoProgressRounds: 20,
				MaxSameModelTexts:   20,
				MaxSameFailureClass: 3,
				Action:              "fail",
			},
		},
	}
}

func newFailureGuardLoop(model *mockModelProvider) *TurnLoop {
	return NewTurnLoop(
		model,
		&refusingToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "run the tests"}}},
	)
}

// 首次到达上限只提醒模型换手段，回合继续，不因一次警告就丢掉已有工作。
func TestFailureStreakWarnsBeforeFailing(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{refusingCall("c1")}},
		{ToolCalls: []types.ToolCall{refusingCall("c2")}},
		{ToolCalls: []types.ToolCall{refusingCall("c3")}},
		{Text: "the command is denied by policy; reporting the blocker"},
	}}
	loop := newFailureGuardLoop(model)

	result, err := loop.Run(context.Background(), failureGuardAgent(6), types.AgentRequest{})
	require.NoError(t, err)
	require.NotEqual(t, types.TurnFailed, result.Status, "first trip warns instead of failing")

	var warned bool
	for _, message := range model.lastMessages {
		if message.Role == "user" && strings.Contains(message.Content, "has failed 3 times in a row") {
			warned = true
		}
	}
	require.True(t, warned, "reaching the cap must hand the model a change-approach notice")
}

// 警告之后仍然以同一错误类连续失败，则判停。
func TestFailureStreakTripsStuckAfterWarning(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{refusingCall("c1")}},
		{ToolCalls: []types.ToolCall{refusingCall("c2")}},
		{ToolCalls: []types.ToolCall{refusingCall("c3")}},
		{ToolCalls: []types.ToolCall{refusingCall("c4")}},
		{ToolCalls: []types.ToolCall{refusingCall("c5")}},
		{ToolCalls: []types.ToolCall{refusingCall("c6")}},
		{Text: "done"},
	}}
	loop := newFailureGuardLoop(model)

	result, err := loop.Run(context.Background(), failureGuardAgent(10), types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status, "repeating the same failure class after the warning is a stall")
	require.Contains(t, result.Error, "same error class")
}

type failureAndAskExecutor struct{}

func (e *failureAndAskExecutor) Execute(_ context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	if name == "AskUserQuestion" {
		return &types.ToolResult{
			Success:      true,
			Content:      `{"question":"Continue?"}`,
			PendingInput: &types.AgentPendingInput{Question: "Continue?"},
		}, nil
	}
	return (&refusingToolExecutor{}).Execute(context.Background(), name, args)
}

// 首次触顶提示后若发生 checkpoint 恢复，"已提示"状态必须保留：第二次触顶
// 要直接判停，不能再次走提示。
func TestFailureStreakWarningPersistsAcrossResume(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{refusingCall("c1")}},
		{ToolCalls: []types.ToolCall{refusingCall("c2")}},
		{ToolCalls: []types.ToolCall{refusingCall("c3")}},
		{ToolCalls: []types.ToolCall{{ID: "ask1", Name: "AskUserQuestion", Arguments: map[string]any{"question": "Continue?"}}}},
		{ToolCalls: []types.ToolCall{refusingCall("c4")}},
		{ToolCalls: []types.ToolCall{refusingCall("c5")}},
		{ToolCalls: []types.ToolCall{refusingCall("c6")}},
		{Text: "done"},
	}}
	store := &memoryCheckpointStore{}
	loop := NewTurnLoop(
		model,
		&failureAndAskExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "run the tests"}}},
	)
	loop.SetCheckpointStore(store)
	agent := failureGuardAgent(10)
	agent.Tools = types.ToolConfig{Builtin: []string{"Bash", "AskUserQuestion"}}

	first, err := loop.Run(context.Background(), agent, types.AgentRequest{
		AgentID: "assistant", AgentTurnID: "turn-failure-resume",
	})
	require.NoError(t, err)
	require.Equal(t, types.TurnWaitingInput, first.Status)
	require.NotNil(t, first.Checkpoint)
	require.Contains(t, first.Checkpoint.LoopState.SoftenedFailures, "Bash\x00permission_policy")

	second, err := loop.Run(context.Background(), agent, types.AgentRequest{
		AgentID: "assistant", AgentTurnID: "turn-failure-resume",
		ContextBlocks:      []types.ContextBlock{{Kind: "input", Text: "yes"}},
		ResumeCheckpointID: first.Checkpoint.ID,
	})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, second.Status, "warned key must survive resume and stop the second trip")
	require.Contains(t, second.Error, "same error class")
}
