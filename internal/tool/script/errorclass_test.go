package script

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestExecutionCarriesInnerErrorClass(t *testing.T) {
	caller := newFakeCaller()
	caller.results["Bash"] = &types.ToolResult{
		Success:    false,
		Error:      "command exited with code 1",
		ErrorClass: types.ToolErrorCommandFailed,
	}
	runner := &Runner{Caller: caller}
	ex, err := runner.Run(context.Background(), RunRequest{
		ScriptID:  "script-inner-class",
		Code:      `return tools.Bash({command: "false"});`,
		ToolNames: []string{"Bash"},
	})
	require.Error(t, err)
	require.Equal(t, types.ToolErrorCommandFailed, ex.ErrorClass)
}
