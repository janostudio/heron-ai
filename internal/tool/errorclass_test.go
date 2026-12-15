package tool

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestNormalizeParametersRenamesAliases(t *testing.T) {
	schema := map[string]any{
		"max_results": map[string]any{
			"type":    "integer",
			"aliases": []string{"head_limit", "limit"},
		},
	}
	normalized, err := NormalizeParameters(schema, map[string]any{"head_limit": 20})
	require.NoError(t, err)
	require.Equal(t, 20, normalized["max_results"])
	require.NotContains(t, normalized, "head_limit")
}

func TestNormalizeParametersCanonicalWins(t *testing.T) {
	schema := map[string]any{
		"max_results": map[string]any{
			"type":    "integer",
			"aliases": []string{"head_limit"},
		},
	}
	normalized, err := NormalizeParameters(schema, map[string]any{"max_results": 5, "head_limit": 20})
	require.NoError(t, err)
	require.Equal(t, 5, normalized["max_results"])
	require.NotContains(t, normalized, "head_limit")
}

func TestNormalizeParametersStillRejectsUnknown(t *testing.T) {
	schema := map[string]any{
		"max_results": map[string]any{"type": "integer"},
	}
	_, err := NormalizeParameters(schema, map[string]any{"nope": 1})
	require.ErrorContains(t, err, "unexpected parameter")
}

func TestClassifyToolError(t *testing.T) {
	tests := []struct {
		message string
		want    types.ToolErrorClass
	}{
		{`unexpected parameter "head_limit" (accepted: path)`, types.ToolErrorInvalidInput},
		{"parameter file is required", types.ToolErrorInvalidInput},
		{"file not found: config/missing.json", types.ToolErrorNotFound},
		{"read /tmp/x: is a directory", types.ToolErrorNotFound},
		{"command timed out", types.ToolErrorTimeout},
		{"approval timeout", types.ToolErrorTimeout},
		{"command exited with code 2", types.ToolErrorCommandFailed},
		{"path escapes workspace: /tmp/x", types.ToolErrorPermission},
		{"access denied by policy", types.ToolErrorPermission},
		{"connection reset by peer", types.ToolErrorTransient},
		{"something else", types.ToolErrorInternal},
	}
	for _, tc := range tests {
		require.Equal(t, tc.want, ClassifyToolError(tc.message), tc.message)
	}
}

func TestApplyResultClassification(t *testing.T) {
	t.Run("keeps explicit class", func(t *testing.T) {
		result := &types.ToolResult{Success: false, Error: "denied", ErrorClass: types.ToolErrorInvalidInput}
		applyResultClassification(result)
		require.Equal(t, types.ToolErrorInvalidInput, result.ErrorClass)
		require.False(t, result.Retryable)
	})
	t.Run("refused becomes permission", func(t *testing.T) {
		result := &types.ToolResult{Success: false, Error: "step refused", Refused: true}
		applyResultClassification(result)
		require.Equal(t, types.ToolErrorPermission, result.ErrorClass)
		require.False(t, result.Retryable)
	})
	t.Run("transient is retryable", func(t *testing.T) {
		result := &types.ToolResult{Success: false, Error: "connection refused"}
		applyResultClassification(result)
		require.Equal(t, types.ToolErrorTransient, result.ErrorClass)
		require.True(t, result.Retryable)
	})
	t.Run("success untouched", func(t *testing.T) {
		result := &types.ToolResult{Success: true, Content: "ok"}
		applyResultClassification(result)
		require.Empty(t, result.ErrorClass)
	})
}

func TestAppendTruncationNotice(t *testing.T) {
	truncated := &types.ToolResult{
		Success:  true,
		Content:  "first lines",
		Metadata: map[string]any{"truncated": true},
	}
	appendTruncationNotice(truncated)
	require.Contains(t, truncated.Content, "output truncated")
	require.Contains(t, truncated.Content, "narrow the request")

	full := &types.ToolResult{Success: true, Content: "all lines", Metadata: map[string]any{"truncated": false}}
	appendTruncationNotice(full)
	require.Equal(t, "all lines", full.Content)

	already := &types.ToolResult{Success: true, Content: "x [output truncated at the configured limit]", Metadata: map[string]any{"truncated": true}}
	appendTruncationNotice(already)
	require.Equal(t, "x [output truncated at the configured limit]", already.Content)
}
