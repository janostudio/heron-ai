package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type stubToolExecutor struct {
	run func(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error)
}

func (s stubToolExecutor) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	return s.run(ctx, name, args)
}

func newBackgroundTestRunner(t *testing.T, run func(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error)) *agent.AsyncToolExecutor {
	t.Helper()
	store := agent.NewFileToolTaskStore(storage.NewFileStore(t.TempDir()))
	return agent.NewAsyncToolExecutor(store, stubToolExecutor{run: run})
}

// 在让出窗口内完成的调用直接返回任务结果（模型看不到句柄）。
func TestMCPBackgroundRunnerReturnsResultWhenFinishedInTime(t *testing.T) {
	runner := newBackgroundTestRunner(t, func(_ context.Context, name string, args map[string]any) (*types.ToolResult, error) {
		return &types.ToolResult{Success: true, Content: "echo: hi"}, nil
	})
	background := mcpBackgroundRunner(runner)

	result, taskID, err := background(context.Background(), "echo", map[string]any{"message": "hi"}, 2*time.Second)
	require.NoError(t, err)
	require.NotEmpty(t, taskID)
	require.NotNil(t, result)
	require.True(t, result.Success)
	require.Contains(t, result.Content, "echo: hi")
}

// 超出让出窗口后返回句柄（result=nil），任务继续在持久任务存储里运行并可被取回。
func TestMCPBackgroundRunnerYieldsHandleWhileRunning(t *testing.T) {
	release := make(chan struct{})
	runner := newBackgroundTestRunner(t, func(_ context.Context, name string, args map[string]any) (*types.ToolResult, error) {
		<-release
		return &types.ToolResult{Success: true, Content: "done later"}, nil
	})
	background := mcpBackgroundRunner(runner)

	start := time.Now()
	result, taskID, err := background(context.Background(), "echo", map[string]any{}, 150*time.Millisecond)
	require.NoError(t, err)
	require.Nil(t, result, "still running: the caller gets a handle instead of a result")
	require.NotEmpty(t, taskID)
	require.Less(t, time.Since(start), 2*time.Second)

	task, err := runner.Load(context.Background(), taskID)
	require.NoError(t, err)
	require.Equal(t, types.ToolTaskRunning, task.Status)

	close(release)
	require.Eventually(t, func() bool {
		latest, loadErr := runner.Load(context.Background(), taskID)
		return loadErr == nil && latest != nil && latest.Status == types.ToolTaskCompleted
	}, 3*time.Second, 20*time.Millisecond, "the background task finishes after the yield")

	latest, err := runner.Load(context.Background(), taskID)
	require.NoError(t, err)
	require.NotNil(t, latest.Result)
	require.Equal(t, "done later", latest.Result.Content)
}
