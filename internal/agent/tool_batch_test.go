package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type batchToolMock struct {
	mu        sync.Mutex
	active    int
	maxActive int
	classes   map[string]types.ToolExecutionSpec
}

func (m *batchToolMock) Execute(_ context.Context, name string, _ map[string]any) (*types.ToolResult, error) {
	m.mu.Lock()
	m.active++
	if m.active > m.maxActive {
		m.maxActive = m.active
	}
	m.mu.Unlock()
	time.Sleep(15 * time.Millisecond)
	m.mu.Lock()
	m.active--
	m.mu.Unlock()
	return &types.ToolResult{Success: true, Content: name}, nil
}

func (m *batchToolMock) ExecutionSpec(name string) types.ToolExecutionSpec {
	return m.classes[name]
}

func TestToolBatchExecutorRunsReadOnlyInParallelAndPreservesOrder(t *testing.T) {
	mock := &batchToolMock{
		classes: map[string]types.ToolExecutionSpec{
			"ReadA": {Class: types.ToolReadOnly},
			"ReadB": {Class: types.ToolReadOnly},
			"Write": {Class: types.ToolSerial},
		},
	}
	executor := NewToolBatchExecutor(mock, 2, true)
	results := executor.Execute(context.Background(), []types.ToolCall{
		{ID: "1", Name: "ReadA"},
		{ID: "2", Name: "ReadB"},
		{ID: "3", Name: "Write"},
	})

	require.Len(t, results, 3)
	require.Equal(t, "ReadA", results[0].Content)
	require.Equal(t, "ReadB", results[1].Content)
	require.Equal(t, "Write", results[2].Content)
	require.Equal(t, 2, mock.maxActive)
}

func TestToolBatchExecutorSerialModeDoesNotOverlap(t *testing.T) {
	mock := &batchToolMock{
		classes: map[string]types.ToolExecutionSpec{
			"ReadA": {Class: types.ToolReadOnly},
			"ReadB": {Class: types.ToolReadOnly},
		},
	}
	executor := NewToolBatchExecutor(mock, 5, false)
	executor.Execute(context.Background(), []types.ToolCall{
		{ID: "1", Name: "ReadA"},
		{ID: "2", Name: "ReadB"},
	})
	require.Equal(t, 1, mock.maxActive)
}

type batchProbeExecutor struct {
	mu        sync.Mutex
	active    int
	maxActive int
	delay     time.Duration
}

func (e *batchProbeExecutor) Execute(_ context.Context, name string, _ map[string]any) (*types.ToolResult, error) {
	e.mu.Lock()
	e.active++
	if e.active > e.maxActive {
		e.maxActive = e.active
	}
	e.mu.Unlock()
	time.Sleep(e.delay)
	e.mu.Lock()
	e.active--
	e.mu.Unlock()
	return &types.ToolResult{Success: true, Content: name}, nil
}

func (e *batchProbeExecutor) ExecutionSpec(string) types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

// Read-only calls in one response run together unless the Agent opts out with
// tool_execution: sequential.
func TestAgentToolExecutionRunsReadOnlyBatchInParallelByDefault(t *testing.T) {
	cases := []struct {
		name          string
		toolExecution string
		wantMaxActive int
	}{
		{name: "default", toolExecution: "", wantMaxActive: 2},
		{name: "sequential", toolExecution: "sequential", wantMaxActive: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := &batchProbeExecutor{delay: 20 * time.Millisecond}
			model := &mockModelProvider{responses: []types.ChatResponse{
				{ToolCalls: []types.ToolCall{
					{ID: "c1", Name: "Read", Arguments: map[string]any{"file": "a.go"}},
					{ID: "c2", Name: "Read", Arguments: map[string]any{"file": "b.go"}},
				}},
				{Text: "done"},
			}}
			loop := NewTurnLoop(
				model,
				probe,
				nil,
				NewRouteParser(),
				nil,
				NewHookExecutor(),
				&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "读两个文件"}}},
			)
			result, err := loop.Run(context.Background(), types.AgentConfig{
				Model: types.ModelConfig{Model: "test-model"},
				Tools: types.ToolConfig{Builtin: []string{"Read"}},
				Loop:  types.LoopConfig{MaxRounds: 3, ToolExecution: tc.toolExecution},
			}, types.AgentRequest{})
			require.NoError(t, err)
			require.NotEqual(t, types.TurnFailed, result.Status)

			probe.mu.Lock()
			defer probe.mu.Unlock()
			require.Equal(t, tc.wantMaxActive, probe.maxActive)
		})
	}
}
