package script

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRefusedStepDoesNotAbortProgram(t *testing.T) {
	caller := newFakeCaller()
	caller.results["Bash"] = &types.ToolResult{
		Success: false,
		Refused: true,
		Error:   "step needs an approval this Agent cannot give",
	}
	r := newRunner(caller)

	ex, err := r.Run(context.Background(), RunRequest{
		ScriptID:  "s-refused",
		ToolNames: []string{"Bash", "Read"},
		Code: `const refused = tools.Bash({command: "rm -rf build"});
const after = tools.Read({file: "notes.md"});
return {ok: refused.ok, refused: refused.refused, next: after.ok};`,
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":false,"refused":true,"next":true}`, ex.Value)
}

func TestFailedStepStillThrows(t *testing.T) {
	caller := newFakeCaller()
	caller.results["Bash"] = &types.ToolResult{Success: false, Error: "command exited with code 1"}
	r := newRunner(caller)

	_, err := r.Run(context.Background(), RunRequest{
		ScriptID:  "s-failed",
		ToolNames: []string{"Bash"},
		Code:      `tools.Bash({command: "false"});`,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command exited with code 1")
}

func TestScriptErrorCarriesNoGoStackFrame(t *testing.T) {
	caller := newFakeCaller()
	caller.results["Bash"] = &types.ToolResult{Success: false, Error: "command exited with code 1"}
	r := newRunner(caller)

	_, err := r.Run(context.Background(), RunRequest{
		ScriptID:  "s-stack",
		ToolNames: []string{"Bash"},
		Code:      `tools.Bash({command: "false"});`,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "script error: ToolCallError: Bash: command exited with code 1")
	assert.NotContains(t, err.Error(), "heron-engine/internal")
	assert.NotContains(t, err.Error(), "(native)")
}
