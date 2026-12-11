package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A fresh directory becomes something the engine can load.
//
// It carries no copy of the built-in skills: those are read from the binary, so
// a workspace that never mentions them is already in step with it.
func TestInitCreatesAWorkspace(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, runInit([]string{root}, io.Discard))

	for _, rel := range []string{
		".agents/flows/default.yml",
		".agents/teams/solo.yml",
		".agents/agents/solo/AGENT.md",
	} {
		require.FileExists(t, filepath.Join(root, rel), rel)
	}
	require.NoDirExists(t, filepath.Join(root, ".agents/skills"),
		"built-in skills live in the binary; installing a copy would be a second version of the same text")
}

// Running it twice keeps what is there: init is also the repair command.
func TestInitKeepsExistingFiles(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, runInit([]string{root}, io.Discard))

	agent := filepath.Join(root, ".agents/agents/solo/AGENT.md")
	require.NoError(t, os.WriteFile(agent, []byte("mine"), 0o644))

	require.NoError(t, runInit([]string{root}, io.Discard))
	content, err := os.ReadFile(agent)
	require.NoError(t, err)
	require.Equal(t, "mine", string(content))

	// --force is the deliberate override.
	require.NoError(t, runInit([]string{"--force", root}, io.Discard))
	content, err = os.ReadFile(agent)
	require.NoError(t, err)
	require.NotEqual(t, "mine", string(content))
}
