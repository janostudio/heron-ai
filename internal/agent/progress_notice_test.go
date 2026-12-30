package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Two rounds in a row that add nothing new must nudge the model to narrow or
// stop, long before the stuck guard ends the turn.
func TestTurnLoopWarnsWhenRoundsStopAddingEvidence(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{{ID: "c1", Name: "Bash", Arguments: map[string]any{"n": 1}}}},
		{ToolCalls: []types.ToolCall{{ID: "c2", Name: "Bash", Arguments: map[string]any{"n": 2}}}},
		{ToolCalls: []types.ToolCall{{ID: "c3", Name: "Bash", Arguments: map[string]any{"n": 3}}}},
		{Text: "done"},
	}}
	loop := NewTurnLoop(model, &mockToolExecutor{}, nil, NewRouteParser(), nil, NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "look"}}})
	agent := types.AgentConfig{
		Model: types.ModelConfig{Model: "test-model"},
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		Loop: types.LoopConfig{
			MaxRounds: 10,
			Stuck: types.StuckConfig{
				MaxSameToolCalls:    20,
				MaxNoProgressRounds: 20,
				MaxSameModelTexts:   20,
				MaxSameFailureClass: 20,
				Action:              "fail",
			},
		},
	}

	_, err := loop.Run(context.Background(), agent, types.AgentRequest{})
	require.NoError(t, err)

	var warned bool
	for _, message := range model.lastMessages {
		if message.Role == "user" && strings.Contains(message.Content, "no new evidence in the last") {
			warned = true
		}
	}
	require.True(t, warned, "repeated identical evidence must prompt the model to narrow or stop")
}
