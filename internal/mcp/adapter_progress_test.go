package mcp

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestAdapter_ProgressNotificationsReachCallback(t *testing.T) {
	type event struct {
		server, tool    string
		progress, total float64
		message         string
	}
	var mu sync.Mutex
	var events []event
	adapter := newMockAdapter(t, Options{
		StartTimeout: 10 * time.Second,
		OnProgress: func(server, tool string, progress, total float64, message string) {
			mu.Lock()
			events = append(events, event{server, tool, progress, total, message})
			mu.Unlock()
		},
	})
	require.NoError(t, adapter.Connect(context.Background(), mockStdioServer(mockModeProgress)))

	result, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, events, 1)
	assert.Equal(t, event{server: "mock", tool: "echo", progress: 50, total: 100, message: "half way"}, events[0])
}

// 进度通知就是“还活着”的信号：空闲看门狗被它重置，总耗时超过空闲阈值也不会被杀。
func TestAdapter_ProgressKeepsIdleWatchdogAlive(t *testing.T) {
	adapter := newMockAdapter(t, Options{StartTimeout: 10 * time.Second})
	server := mockStdioServer(mockModeProgressSlow)
	server.Idle = 300 * time.Millisecond
	require.NoError(t, adapter.Connect(context.Background(), server))

	result, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.NoError(t, err)
	require.True(t, result.Success)
}

func TestAdapter_IdleTimeoutFiresWithoutResponseOrProgress(t *testing.T) {
	adapter := newMockAdapter(t, Options{StartTimeout: 10 * time.Second})
	server := mockStdioServer(mockModeSlowCall)
	server.Idle = 150 * time.Millisecond
	require.NoError(t, adapter.Connect(context.Background(), server))

	start := time.Now()
	_, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no response or progress for")
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestAdapter_BackgroundYieldsHandleWithCleanArgs(t *testing.T) {
	var gotName string
	var gotArgs map[string]any
	var gotYield time.Duration
	adapter := newMockAdapter(t, Options{
		StartTimeout: 10 * time.Second,
		Background: func(_ context.Context, name string, args map[string]any, yield time.Duration) (*types.ToolResult, string, error) {
			gotName, gotArgs, gotYield = name, args, yield
			return nil, "mcp-task-1", nil
		},
	})
	server := mockStdioServer("")
	server.Yield = 400 * time.Millisecond
	require.NoError(t, adapter.Connect(context.Background(), server))

	result, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Equal(t, "echo", gotName)
	assert.Equal(t, 400*time.Millisecond, gotYield)
	assert.Equal(t, "hi", gotArgs["message"])
	_, marked := gotArgs[directExecutionArg]
	assert.False(t, marked, "the background hook receives the model's arguments only")
	assert.Equal(t, "running", result.Metadata["status"])
	assert.Equal(t, "mcp-task-1", result.Metadata["task_id"])
	assert.Contains(t, result.Content, "mcp-task-1")
	assert.Contains(t, result.Content, "Collect")
}

func TestAdapter_BackgroundReturnsFinishedResultDirectly(t *testing.T) {
	adapter := newMockAdapter(t, Options{
		StartTimeout: 10 * time.Second,
		Background: func(context.Context, string, map[string]any, time.Duration) (*types.ToolResult, string, error) {
			return &types.ToolResult{Success: true, Content: "finished in time"}, "mcp-task-2", nil
		},
	})
	require.NoError(t, adapter.Connect(context.Background(), mockStdioServer("")))

	result, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.NoError(t, err)
	assert.Contains(t, result.Content, "finished in time")
	assert.Nil(t, result.Metadata)
}

func TestAdapter_DirectExecutionBypassesBackground(t *testing.T) {
	backgroundCalled := false
	adapter := newMockAdapter(t, Options{
		StartTimeout: 10 * time.Second,
		Background: func(context.Context, string, map[string]any, time.Duration) (*types.ToolResult, string, error) {
			backgroundCalled = true
			return nil, "should-not-happen", nil
		},
	})
	require.NoError(t, adapter.Connect(context.Background(), mockStdioServer("")))

	result, err := adapter.CallTool(context.Background(), "echo", WithDirectExecution(map[string]any{"message": "inner"}))
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Content, "echo: inner")
	assert.False(t, backgroundCalled, "the inner execution of a background task runs directly")
}

func TestAdapter_NegativeYieldDisablesBackground(t *testing.T) {
	backgroundCalled := false
	adapter := newMockAdapter(t, Options{
		StartTimeout: 10 * time.Second,
		Background: func(context.Context, string, map[string]any, time.Duration) (*types.ToolResult, string, error) {
			backgroundCalled = true
			return nil, "should-not-happen", nil
		},
	})
	server := mockStdioServer("")
	server.Yield = -time.Millisecond
	require.NoError(t, adapter.Connect(context.Background(), server))

	result, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "hi"})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Content, "echo: hi")
	assert.False(t, backgroundCalled)
}

func TestServerFromConfigMapsYieldAndIdle(t *testing.T) {
	server := ServerFromConfig(types.MCPServerConfig{Name: "x", YieldTimeMs: 500, IdleTimeoutMs: 250})
	assert.Equal(t, 500*time.Millisecond, server.Yield)
	assert.Equal(t, 250*time.Millisecond, server.Idle)
}

func TestConsumeDirectExecutionStripsMarker(t *testing.T) {
	clean, direct := consumeDirectExecution(WithDirectExecution(map[string]any{"message": "hi"}))
	require.True(t, direct)
	_, marked := clean[directExecutionArg]
	assert.False(t, marked)
	assert.Equal(t, "hi", clean["message"])

	untouched, direct := consumeDirectExecution(map[string]any{"message": "hi"})
	assert.False(t, direct)
	assert.Equal(t, "hi", untouched["message"])
}
