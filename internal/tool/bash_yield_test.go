package tool

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBashYieldReturnsHandleAndPollGetsCompletion(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command":       "sleep 0.3; printf done",
		"yield_time_ms": 50,
		"timeout_ms":    5000,
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "running", result.Metadata["status"])
	id, _ := result.Metadata["bash_id"].(string)
	require.NotEmpty(t, id)
	require.Contains(t, result.Content, "still running")
	require.Contains(t, result.Content, id)

	polled, err := tool.Execute(context.Background(), map[string]any{
		"bash_id":       id,
		"yield_time_ms": 3000,
	})
	require.NoError(t, err)
	require.True(t, polled.Success)
	require.Equal(t, "completed", polled.Metadata["status"])
	require.Equal(t, 0, polled.Metadata["exit_code"])
	require.Contains(t, polled.Content, "done")
}

func TestBashPollReturnsOnlyNewOutput(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command":       "printf first; sleep 0.25; printf second",
		"yield_time_ms": 100,
		"timeout_ms":    5000,
	})
	require.NoError(t, err)
	require.Equal(t, "running", result.Metadata["status"])
	id, _ := result.Metadata["bash_id"].(string)
	require.Contains(t, result.Content, "first")
	require.NotContains(t, result.Content, "second")

	polled, err := tool.Execute(context.Background(), map[string]any{
		"bash_id":       id,
		"yield_time_ms": 3000,
	})
	require.NoError(t, err)
	require.Equal(t, "completed", polled.Metadata["status"])
	require.Contains(t, polled.Content, "second")
	require.NotContains(t, polled.Content, "first", "a poll returns only what is new since the previous call")
}

func TestBashPollTimesOutWithoutKillingTheCommand(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command":       "sleep 0.4; printf late",
		"yield_time_ms": 30,
		"timeout_ms":    5000,
	})
	require.NoError(t, err)
	id, _ := result.Metadata["bash_id"].(string)
	require.NotEmpty(t, id)

	stillRunning, err := tool.Execute(context.Background(), map[string]any{
		"bash_id":       id,
		"yield_time_ms": 50,
	})
	require.NoError(t, err)
	require.Equal(t, "running", stillRunning.Metadata["status"])
	require.True(t, stillRunning.Success)

	final, err := tool.Execute(context.Background(), map[string]any{
		"bash_id":       id,
		"yield_time_ms": 3000,
	})
	require.NoError(t, err)
	require.Equal(t, "completed", final.Metadata["status"])
	require.Contains(t, final.Content, "late")
}

func TestBashStopTerminatesYieldedCommand(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command":       "sleep 30",
		"yield_time_ms": 50,
		"timeout_ms":    60000,
	})
	require.NoError(t, err)
	require.Equal(t, "running", result.Metadata["status"])
	id, _ := result.Metadata["bash_id"].(string)

	started := time.Now()
	stopped, err := tool.Execute(context.Background(), map[string]any{
		"bash_id": id,
		"stop":    true,
	})
	require.NoError(t, err)
	require.Less(t, time.Since(started), 5*time.Second)
	require.False(t, stopped.Success)
	require.Equal(t, "stopped", stopped.Metadata["status"])
	require.Contains(t, stopped.Error, "stopped")
}

func TestBashUnknownHandleIsAnError(t *testing.T) {
	tool := NewBashTool(newTestWorkspace(t, t.TempDir()))
	result, err := tool.Execute(context.Background(), map[string]any{"bash_id": "bash_missing"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "unknown bash_id")
}

func TestBashParametersAllowBashIDOnly(t *testing.T) {
	tool := NewBashTool(newTestWorkspace(t, t.TempDir()))
	require.NoError(t, ValidateParameters(tool.Parameters(), map[string]any{"bash_id": "bash_x"}))
	require.NoError(t, ValidateParameters(tool.Parameters(), map[string]any{"command": "echo hi"}))
}

// 工具调用自己的 ctx 在 Execute 返回后会被取消；被 yield 的后台命令不能因此被杀死，
// 否则下一步用 bash_id 轮询只能拿到 canceled。
func TestBashYieldSurvivesCallerContextCancellation(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))
	ctx, cancel := context.WithCancel(context.Background())

	result, err := tool.Execute(ctx, map[string]any{
		"command":       "sleep 0.3; printf survived",
		"yield_time_ms": 30,
		"timeout_ms":    5000,
	})
	require.NoError(t, err)
	require.Equal(t, "running", result.Metadata["status"])
	id, _ := result.Metadata["bash_id"].(string)
	cancel() // the per-call context ends as soon as the tool returns

	polled, err := tool.Execute(context.Background(), map[string]any{
		"bash_id":       id,
		"yield_time_ms": 3000,
	})
	require.NoError(t, err)
	require.Equal(t, "completed", polled.Metadata["status"])
	require.True(t, polled.Success)
	require.Contains(t, polled.Content, "survived")
}

// settings.json 的 tools.bash 默认值要真的作用到 BashTool：让出窗口被改短后，
// 前台调用按新窗口返回 running。
func TestBashYieldHonorsConfiguredBashOptions(t *testing.T) {
	tool := NewBashTool(newTestWorkspace(t, t.TempDir()), BashOptions{
		DefaultTimeout: 5 * time.Second,
		YieldTimeout:   30 * time.Millisecond,
	})
	start := time.Now()
	result, err := tool.Execute(context.Background(), map[string]any{"command": "sleep 5"})
	require.NoError(t, err)
	require.Equal(t, "running", result.Metadata["status"])
	require.Less(t, time.Since(start), 2*time.Second, "the configured yield window bounds the foreground wait")
	id, _ := result.Metadata["bash_id"].(string)
	require.NotEmpty(t, id)
	stopped, err := tool.Execute(context.Background(), map[string]any{"bash_id": id, "stop": true})
	require.NoError(t, err)
	require.Equal(t, "stopped", stopped.Metadata["status"])
}

// 命令总上限同样来自 tools.bash：配小了就该按那个上限 timed_out，而不是等内置的 30 分钟。
func TestBashDeadlineHonorsConfiguredBashOptions(t *testing.T) {
	tool := NewBashTool(newTestWorkspace(t, t.TempDir()), BashOptions{
		DefaultTimeout: 80 * time.Millisecond,
		YieldTimeout:   3 * time.Second,
	})
	result, err := tool.Execute(context.Background(), map[string]any{"command": "sleep 5"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, "timed_out", result.Metadata["status"])
}
