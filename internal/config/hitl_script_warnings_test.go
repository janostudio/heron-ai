package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A program that writes with a shell command calls Bash, never Write. Requiring
// Write therefore leaves that path open, and the warning is the only place the
// gap becomes visible before someone trusts the posture.
func TestHITLScriptWarningsReportsBashBypass(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"programmatic": {
			Name:  "programmatic",
			Tools: types.ToolConfig{Builtin: []string{"REPL"}},
			HITL:  &types.HITLConfig{Enabled: true, Require: []string{"Write"}},
		},
		"direct": {
			Name:  "direct",
			Tools: types.ToolConfig{Builtin: []string{"Write"}},
			HITL:  &types.HITLConfig{Enabled: true, Require: []string{"Write"}},
		},
		"programmatic-no-hitl": {
			Name:  "programmatic-no-hitl",
			Tools: types.ToolConfig{Builtin: []string{"REPL"}},
		},
	}}

	warnings := HITLScriptWarnings(defs)
	require.Len(t, warnings, 1, "only the agent that can reach a shell is reported")
	require.Contains(t, warnings[0], "programmatic")
	require.Contains(t, warnings[0], "Write")
}

// Requiring Bash is honest about what it gates: it covers every shell call,
// reads included. There is no gap to name.
func TestHITLScriptWarningsIgnoresBashItself(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"reader": {
			Name:  "reader",
			Tools: types.ToolConfig{Builtin: []string{"REPL", "Bash"}},
			HITL:  &types.HITLConfig{Enabled: true, Require: []string{"Bash"}},
		},
	}}
	require.Empty(t, HITLScriptWarnings(defs))
}

// Bash declared directly, without REPL, still reaches a shell: the same gap
// exists for an agent whose only code tool is the shell.
func TestHITLScriptWarningsCoversDirectBash(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"shell": {
			Name:  "shell",
			Tools: types.ToolConfig{Builtin: []string{"Bash", "Write"}},
			HITL:  &types.HITLConfig{Enabled: true, Require: []string{"Write"}},
		},
	}}
	require.Len(t, HITLScriptWarnings(defs), 1)
}
