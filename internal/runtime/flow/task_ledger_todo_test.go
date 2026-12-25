package flow

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTodoRefsOfFormatsBothArgumentShapes(t *testing.T) {
	require.Equal(t, "B1,B2", todoRefsOf(map[string]any{"todo_refs": []string{"B1", "B2"}}))
	require.Equal(t, "B1,B2", todoRefsOf(map[string]any{"todo_refs": []any{"B1", "B2"}}))
	require.Equal(t, "", todoRefsOf(map[string]any{}))
	require.Equal(t, "", todoRefsOf(map[string]any{"todo_refs": nil}))
}
