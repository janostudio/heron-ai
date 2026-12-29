package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestInjectedBuiltinDefaultsToHybrid pins the default surface: every declared
// builtin is injected directly AND scriptable builtins join the sandbox; REPL is
// added automatically because there is something for a program to call.
func TestInjectedBuiltinDefaultsToHybrid(t *testing.T) {
	config := ToolConfig{Builtin: []string{"Bash", "Read"}}
	require.Equal(t, []string{"Bash", "Read", "REPL"}, config.InjectedBuiltin())
	require.Equal(t, []string{"Bash", "Read"}, config.SandboxBuiltin())
	require.Equal(t, []string{"Bash", "Read", "REPL"}, config.CallableBuiltin())

	// Coordination-only definitions have nothing scriptable: no REPL is injected.
	onlyTeam := ToolConfig{Builtin: []string{"Team", "State"}}
	require.Equal(t, []string{"Team", "State"}, onlyTeam.InjectedBuiltin())
	require.Empty(t, onlyTeam.SandboxBuiltin())

	// An MCP tool lives in the sandbox only, so REPL is injected for it too.
	mcpOnly := ToolConfig{Builtin: []string{"Team"}, MCP: []string{"github_search"}}
	require.Equal(t, []string{"Team", "REPL"}, mcpOnly.InjectedBuiltin())
}

// TestDeclaringREPLImpliesCodeToolsInBothPlaces keeps the legacy implication: a
// definition that lists REPL without the code tools still gets them, now both
// directly and inside the sandbox.
func TestDeclaringREPLImpliesCodeToolsInBothPlaces(t *testing.T) {
	config := ToolConfig{Builtin: []string{"REPL", "Team", "TodoWrite"}}
	require.True(t, config.DeclaresREPL())
	require.Equal(t,
		[]string{"REPL", "Team", "TodoWrite", "Bash", "Read", "Write", "Grep", "Glob"},
		config.InjectedBuiltin())
	require.Equal(t, []string{"Bash", "Read", "Write", "Grep", "Glob"}, config.SandboxBuiltin())
	require.Equal(t,
		[]string{"REPL", "Team", "TodoWrite", "Bash", "Read", "Write", "Grep", "Glob"},
		config.CallableBuiltin())
}

// TestDeclaringREPLKeepsListedCodeToolsDirectAndSandboxed: a code tool listed
// next to REPL is no longer removed from the direct surface; both surfaces carry
// it and CallableBuiltin stays deduplicated.
func TestDeclaringREPLKeepsListedCodeToolsDirectAndSandboxed(t *testing.T) {
	config := ToolConfig{Builtin: []string{"Bash", "REPL", "Team"}}
	require.Equal(t,
		[]string{"Bash", "REPL", "Team", "Read", "Write", "Grep", "Glob"},
		config.InjectedBuiltin())
	require.Equal(t, []string{"Bash", "Read", "Write", "Grep", "Glob"}, config.SandboxBuiltin())
	require.Equal(t,
		[]string{"Bash", "REPL", "Team", "Read", "Write", "Grep", "Glob"},
		config.CallableBuiltin(), "no name appears twice")
}

// TestDirectMovesToolsIntoTheSandbox is the whole point of the field: the injected
// list shrinks, the sandbox list grows by exactly the tools that left.
func TestDirectMovesToolsIntoTheSandbox(t *testing.T) {
	config := ToolConfig{
		Builtin: []string{"Bash", "Read", "Grep", "REPL", "Team"},
		Direct:  []string{"REPL", "Team"},
	}
	require.Equal(t, []string{"REPL", "Team"}, config.InjectedBuiltin())
	require.Equal(t, []string{"Bash", "Read", "Grep"}, config.SandboxBuiltin())
}

// TestSandboxKeepsDeclarationOrder guards the order of the catalog: the model reads
// it, and a stable order is what makes two runs comparable.
func TestSandboxKeepsDeclarationOrder(t *testing.T) {
	config := ToolConfig{
		Builtin: []string{"Read", "Bash", "REPL", "Grep"},
		Direct:  []string{"REPL"},
	}
	require.Equal(t, []string{"Read", "Bash", "Grep"}, config.SandboxBuiltin())
}
