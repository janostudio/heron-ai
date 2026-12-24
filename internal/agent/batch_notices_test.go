package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// sequenceToolExecutor returns its scripted results in call order, which lets a
// test drive a multi-tool batch where an earlier call trips a guard notice.
type sequenceToolExecutor struct {
	results []*types.ToolResult
	index   int
}

func (e *sequenceToolExecutor) Execute(context.Context, string, map[string]any) (*types.ToolResult, error) {
	if e.index < len(e.results) {
		result := e.results[e.index]
		e.index++
		return result, nil
	}
	return &types.ToolResult{Success: true, Content: "ok"}, nil
}

func newNoticeLoopFixture(t *testing.T, responses []types.ChatResponse, results []*types.ToolResult) (*TurnLoop, *mockModelProvider) {
	t.Helper()
	model := &mockModelProvider{responses: responses}
	loop := NewTurnLoop(
		model,
		&sequenceToolExecutor{results: results},
		NewGuardrailChecker(nil, nil),
		NewRouteParser(),
		NewHITLGate(time.Minute),
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hello"}}},
	)
	loop.SetSessionWriter(&fakeSessionWriter{})
	return loop, model
}

func TestBatchFailureNoticeDoesNotHideLaterToolResults(t *testing.T) {
	failed := func(message string) *types.ToolResult {
		return &types.ToolResult{
			Success:    false,
			Error:      message,
			ErrorClass: types.ToolErrorCommandFailed,
		}
	}
	loop, model := newNoticeLoopFixture(t, []types.ChatResponse{
		{Text: "try one", ToolCalls: []types.ToolCall{{ID: "a1", Name: "Bash"}}, Usage: types.TokenUsage{TotalTokens: 10}},
		{Text: "try two", ToolCalls: []types.ToolCall{{ID: "a2", Name: "Bash"}}, Usage: types.TokenUsage{TotalTokens: 10}},
		{Text: "try batch", ToolCalls: []types.ToolCall{
			{ID: "b1", Name: "Bash"},
			{ID: "b2", Name: "Bash"},
		}, Usage: types.TokenUsage{TotalTokens: 10}},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, []*types.ToolResult{
		failed("command failed: exit status 1"),
		failed("command failed: exit status 1"),
		failed("command failed: exit status 1"),
		{Success: true, Content: "second batch result"},
	})

	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		Loop:  types.LoopConfig{MaxRounds: 5},
	}
	_, err := loop.Run(context.Background(), agent, types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	})
	require.NoError(t, err)

	lastToolIndex := -1
	noticeIndex := -1
	survivingResult := false
	for index, msg := range model.lastMessages {
		require.NotContains(t, msg.Content, "the tool call did not return a result",
			"a tool result of the batch was replaced by an interrupted placeholder")
		if msg.Role == "tool" {
			lastToolIndex = index
			if msg.ToolCallID == "b2" && strings.Contains(msg.Content, "second batch result") {
				survivingResult = true
			}
		}
		if msg.Role == "user" && strings.Contains(msg.Content, "has failed 3 times in a row") {
			noticeIndex = index
		}
	}
	require.True(t, survivingResult, "the second tool result of the batch must stay visible to the model")
	require.NotEqual(t, -1, noticeIndex, "the failure notice must still be sent")
	require.Greater(t, noticeIndex, lastToolIndex, "the notice follows the whole batch of tool results")
}

func TestBatchRepeatedReadNoticeDoesNotHideLaterToolResults(t *testing.T) {
	readArgs := map[string]any{"file_path": "a.go"}
	loop, model := newNoticeLoopFixture(t, []types.ChatResponse{
		{Text: "read one", ToolCalls: []types.ToolCall{{ID: "r1", Name: "Read", Arguments: readArgs}}, Usage: types.TokenUsage{TotalTokens: 10}},
		{Text: "read batch", ToolCalls: []types.ToolCall{
			{ID: "r2", Name: "Read", Arguments: readArgs},
			{ID: "r3", Name: "Read", Arguments: readArgs},
		}, Usage: types.TokenUsage{TotalTokens: 10}},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, []*types.ToolResult{
		{Success: true, Content: "same bytes"},
		{Success: true, Content: "same bytes"},
		{Success: true, Content: "second read result"},
	})

	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop: types.LoopConfig{
			MaxRounds: 4,
			Stuck:     types.StuckConfig{MaxRepeatedReads: 2},
		},
	}
	_, err := loop.Run(context.Background(), agent, types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	})
	require.NoError(t, err)

	lastToolIndex := -1
	noticeIndex := -1
	survivingResult := false
	for index, msg := range model.lastMessages {
		require.NotContains(t, msg.Content, "the tool call did not return a result",
			"a tool result of the batch was replaced by an interrupted placeholder")
		if msg.Role == "tool" {
			lastToolIndex = index
			if msg.ToolCallID == "r3" && strings.Contains(msg.Content, "second read result") {
				survivingResult = true
			}
		}
		if msg.Role == "user" && strings.Contains(msg.Content, "same content") {
			noticeIndex = index
		}
	}
	require.True(t, survivingResult, "the second read result of the batch must stay visible to the model")
	require.NotEqual(t, -1, noticeIndex, "the repeated-read notice must still be sent")
	require.Greater(t, noticeIndex, lastToolIndex, "the notice follows the whole batch of tool results")
}
