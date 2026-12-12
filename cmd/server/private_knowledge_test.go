package main

import (
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// captureStderr is captureOutput's counterpart: the configuration warnings go to
// stderr so they stay separable from the flow listing on stdout.
func captureStderr(t *testing.T, run func()) string {
	t.Helper()
	original := os.Stderr
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = writer

	done := make(chan string, 1)
	go func() {
		raw, _ := io.ReadAll(reader)
		done <- string(raw)
	}()

	run()

	require.NoError(t, writer.Close())
	os.Stderr = original
	return <-done
}

// The printer decides "has private knowledge" by reading the tree, so this
// covers the wiring --check-config depends on: the definition alone cannot
// answer it.
func TestPrintPrivateKnowledgeBashWarningsReadsTheTree(t *testing.T) {
	t.Chdir(t.TempDir())
	files := storage.NewFileStore(".")
	require.NoError(t, files.Write(".agents/agents/holder/knowledge/a.md",
		[]byte("---\nid: a\n---\nbody\n")))

	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"holder": {Name: "holder", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
		"clean":  {Name: "clean", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}}

	out := captureStderr(t, func() { printPrivateKnowledgeBashWarnings(defs) })
	require.Contains(t, out, `agent "holder"`)
	require.Contains(t, out, "Bash is withheld at run time")
	require.NotContains(t, out, `agent "clean"`, "an Agent with no private tree keeps its Bash")
}

// A tree with nothing loadable in it costs no tool, so it must not warn either.
func TestPrintPrivateKnowledgeBashWarningsIgnoresEmptyTree(t *testing.T) {
	t.Chdir(t.TempDir())
	files := storage.NewFileStore(".")
	require.NoError(t, files.Write(".agents/agents/holder/knowledge/index.md", []byte("# index\n")))

	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"holder": {Name: "holder", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}}

	require.Empty(t, captureStderr(t, func() { printPrivateKnowledgeBashWarnings(defs) }))
}

// An unreadable tree is not the same answer as "no private knowledge": the
// run-time gate treats it as private and withholds Bash, so the check has to
// say so rather than stay quiet and let the first shell call fail.
func TestPrintPrivateKnowledgeBashWarningsReportsUnreadableTree(t *testing.T) {
	t.Chdir(t.TempDir())
	files := storage.NewFileStore(".")
	require.NoError(t, files.Write(".agents/agents/holder/knowledge", []byte("not a directory")))

	defs := &types.Definitions{Agents: map[string]types.AgentConfig{
		"holder": {Name: "holder", Tools: types.ToolConfig{Builtin: []string{"Bash"}}},
	}}

	out := captureStderr(t, func() { printPrivateKnowledgeBashWarnings(defs) })
	require.Contains(t, out, "could not be read")
}
