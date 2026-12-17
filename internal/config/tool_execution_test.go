package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Omitting tool_execution runs read-only batches in parallel; only sequential
// is a supported value, so the retired parallel_safe spelling must fail at load
// instead of being silently ignored.
func TestValidateAgentPolicyToolExecution(t *testing.T) {
	require.NoError(t, validateAgentPolicy(types.AgentConfig{Name: "default"}))
	require.NoError(t, validateAgentPolicy(types.AgentConfig{
		Name: "serial",
		Loop: types.LoopConfig{ToolExecution: "sequential"},
	}))

	err := validateAgentPolicy(types.AgentConfig{
		Name: "legacy",
		Loop: types.LoopConfig{ToolExecution: "parallel_safe"},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "loop.tool_execution")
}
