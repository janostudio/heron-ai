package script

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// REPL 的执行预算来自配置（Options.Timeout），不再是写死的 60s 默认：
// 无限循环的脚本按配置的预算被看门狗打断，并在错误里说清完成了哪些步骤。
func TestScriptToolUsesConfiguredBudgetAndReportsSteps(t *testing.T) {
	caller := newFakeCaller()
	tool := NewScriptTool(caller, newMemStore(), nil, Options{
		Timeout:   120 * time.Millisecond,
		MaxSteps:  10,
		MaxOutput: 4096,
	})
	ctx := WithToolNames(context.Background(), []string{"Read"})

	start := time.Now()
	result, err := tool.Execute(ctx, map[string]any{
		"code": `const r = tools.Read({file: "a.txt"}); while (true) {}`,
	})
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second, "the configured budget bounds the run")
	require.False(t, result.Success)
	require.Contains(t, result.Error, "compute budget")
	require.Contains(t, result.Error, "1 steps completed")
	require.Contains(t, result.Error, "last tool: Read")
	require.Equal(t, true, result.Metadata["timed_out"])
	require.Equal(t, 1, result.Metadata["steps"])
}

// 每个内层工具调用开始时都上报进度，长脚本不再是黑盒。
func TestScriptToolReportsInnerStepProgress(t *testing.T) {
	caller := newFakeCaller()
	type hit struct {
		step int
		tool string
	}
	var seen []hit
	tool := NewScriptTool(caller, newMemStore(), nil, Options{
		MaxSteps:  10,
		MaxOutput: 4096,
		Progress: func(step int, tool string) {
			seen = append(seen, hit{step: step, tool: tool})
		},
	})
	ctx := WithToolNames(context.Background(), []string{"Read"})

	result, err := tool.Execute(ctx, map[string]any{
		"code": `tools.Read({file: "a"}); tools.Read({file: "b"}); return 1;`,
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, []hit{{0, "Read"}, {1, "Read"}}, seen)
}
