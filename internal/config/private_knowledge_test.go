package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The pair is refused at run time, so the definition that carries it is
// reported before the round is spent.
func TestPrivateKnowledgeBashWarningsReportsTheWithheldShell(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"holder": {Name: "holder", Tools: types.ToolConfig{Builtin: []string{"Bash", "Read"}}},
		"clean":  {Name: "clean", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}}

	warnings := PrivateKnowledgeBashWarnings(defs, map[string]bool{"holder": true})
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], `"holder"`)
	require.Contains(t, warnings[0], ".agents/knowledge")
}

// REPL is the same grant as Bash (it implies the code tools), so declaring only
// REPL has to be reported too — a check that looked at tools.builtin alone would
// miss the case the issue was about.
func TestPrivateKnowledgeBashWarningsCoversRepl(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"scripted": {Name: "scripted", Tools: types.ToolConfig{Builtin: []string{"REPL", "Team"}}},
	}}

	warnings := PrivateKnowledgeBashWarnings(defs, map[string]bool{"scripted": true})
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "REPL")
}

// No shell declared means nothing is withheld, and an Agent with no private
// knowledge keeps its Bash: reporting either would be noise.
func TestPrivateKnowledgeBashWarningsStaysQuiet(t *testing.T) {
	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"reader": {Name: "reader", Tools: types.ToolConfig{Builtin: []string{"Read", "Grep"}}},
		"clean":  {Name: "clean", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}}

	require.Empty(t, PrivateKnowledgeBashWarnings(defs, map[string]bool{"reader": true, "clean": false}))
	require.Empty(t, PrivateKnowledgeBashWarnings(nil, map[string]bool{"reader": true}))
}
