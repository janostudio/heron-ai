package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestBashFailureCarriesStderrTail(t *testing.T) {
	dir := t.TempDir()
	bash := NewBashTool(newTestWorkspace(t, dir))
	result, err := bash.Execute(context.Background(), map[string]any{
		"command": "echo \"ls: cannot access '.agents/knowledge': No such file or directory\" >&2; exit 2",
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "command exited with code 2")
	require.Contains(t, result.Error, "No such file or directory")
	require.Equal(t, types.ToolErrorNotFound, ClassifyToolError(result.Error))
}

func TestBashFailureErrorTailIsBounded(t *testing.T) {
	dir := t.TempDir()
	bash := NewBashTool(newTestWorkspace(t, dir))
	long := strings.Repeat("x", 1000) + "tail-marker"
	result, err := bash.Execute(context.Background(), map[string]any{
		"command": "printf '%s' '" + long + "' >&2; exit 1",
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "tail-marker")
	require.LessOrEqual(t, len([]rune(result.Error)), len("command exited with code 1: ")+300)
}
