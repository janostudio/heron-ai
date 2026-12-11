package skillsync

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// A copy that is byte for byte what the engine ships duplicates the built-in
// definition and only freezes it at an old version.
func TestPruneRemovesIdenticalCopy(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{
		"meta/AGENT.md":      {Data: []byte("v1")},
		"other/AGENT.md":     {Data: []byte("untouched")},
	}
	agentDir := filepath.Join(root, ".agents/agents/meta")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("v1"), 0o644))

	result, err := Prune(root, "agents", source)
	require.NoError(t, err)
	require.Equal(t, []string{"agents/meta"}, result.Removed)
	require.NoDirExists(t, agentDir)
}

// A copy the reader edited is their version of the definition; it keeps winning
// at load time and is never deleted.
func TestPruneKeepsEditedCopy(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{"meta/AGENT.md": {Data: []byte("v1")}}
	agentDir := filepath.Join(root, ".agents/agents/meta")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("my edit"), 0o644))

	result, err := Prune(root, "agents", source)
	require.NoError(t, err)
	require.Equal(t, []string{"agents/meta"}, result.Kept)
	require.FileExists(t, filepath.Join(agentDir, "AGENT.md"))
}

// A copy with an extra file is an edit too: the file is someone's work.
func TestPruneKeepsCopyWithExtraFile(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{"meta/AGENT.md": {Data: []byte("v1")}}
	agentDir := filepath.Join(root, ".agents/agents/meta")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("v1"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "NOTES.md"), []byte("mine"), 0o644))

	result, err := Prune(root, "agents", source)
	require.NoError(t, err)
	require.Equal(t, []string{"agents/meta"}, result.Kept)
	require.FileExists(t, filepath.Join(agentDir, "NOTES.md"))
}

// Nothing to prune when the workspace never copied anything.
func TestPruneLeavesAbsentCopiesAlone(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{"meta/AGENT.md": {Data: []byte("v1")}}

	result, err := Prune(root, "agents", source)
	require.NoError(t, err)
	require.Empty(t, result.Removed)
	require.Empty(t, result.Kept)
}
