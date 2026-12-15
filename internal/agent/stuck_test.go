package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// repeatingContentExecutor returns the same content for different reads, which
// is what a model searching the same answer under different filenames sees.
type repeatingContentExecutor struct{}

func (repeatingContentExecutor) Execute(_ context.Context, _ string, _ map[string]any) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true, Content: "same body"}, nil
}

func TestStuckGuardNoProgressCountsOnlyNewEvidence(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{{ID: "c1", Name: "Read", Arguments: map[string]any{"file": "a.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c2", Name: "Read", Arguments: map[string]any{"file": "b.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c3", Name: "Read", Arguments: map[string]any{"file": "c.go"}}}},
		{Text: "done"},
	}}
	loop := NewTurnLoop(
		model,
		repeatingContentExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "task"}}},
	)

	result, err := loop.Run(context.Background(), types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop: types.LoopConfig{
			MaxRounds: 10,
			Stuck: types.StuckConfig{
				MaxNoProgressRounds: 2,
				MaxSameToolCalls:    20,
				MaxRepeatedReads:    20,
				Action:              "fail",
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "no measurable progress")
}
