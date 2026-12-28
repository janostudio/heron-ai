package script

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A syntax error names the source line and a fix hint: goja reports only a
// line/column against the wrapped function body, and without the text the
// model rewrites the whole program and often repeats the same slip.
func TestSyntaxErrorCarriesSourceLineAndHint(t *testing.T) {
	runner := &Runner{Caller: newFakeCaller()}
	_, err := runner.Run(context.Background(), RunRequest{
		ScriptID: "syntax",
		Code:     "const a = 1;\nconst b = tools.Read({file: \"x\"};\nreturn b;",
	})
	require.Error(t, err)
	message := err.Error()
	require.Contains(t, message, "SyntaxError")
	require.Contains(t, message, "Source line 2")
	require.Contains(t, message, `tools.Read({file: "x"};`)
	require.Contains(t, message, "Hint:")
}

// A program that made a single batchable tool call carries a hint naming the
// batching mechanism; one that already batched does not.
func TestScriptToolHintsSingleReadCall(t *testing.T) {
	caller := newFakeCaller()
	tool := NewScriptTool(caller, newMemStore(), nil, Options{MaxSteps: 10, MaxOutput: 4096})
	ctx := WithToolNames(context.Background(), []string{"Read"})

	single, err := tool.Execute(ctx, map[string]any{"code": `return tools.Read({file: "a"}).content;`})
	require.NoError(t, err)
	require.True(t, single.Success)
	require.Contains(t, single.Content, "[hint]")
	require.Contains(t, single.Content, "tools.all")

	batched, err := tool.Execute(ctx, map[string]any{
		"code": `const rs = tools.all([{name: "Read", args: {file: "a"}}, {name: "Read", args: {file: "b"}}]); return rs.length;`,
	})
	require.NoError(t, err)
	require.True(t, batched.Success)
	require.NotContains(t, batched.Content, "[hint]")
}

// A single Write call is not hinted: writes are single by nature.
func TestScriptToolDoesNotHintSingleWrite(t *testing.T) {
	caller := newFakeCaller()
	tool := NewScriptTool(caller, newMemStore(), nil, Options{MaxSteps: 10, MaxOutput: 4096, Timeout: time.Second})
	ctx := WithToolNames(context.Background(), []string{"Write"})

	result, err := tool.Execute(ctx, map[string]any{"code": `return tools.Write({file: "x", content: "y"}).content;`})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.NotContains(t, result.Content, "[hint]")
}
