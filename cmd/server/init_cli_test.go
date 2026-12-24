package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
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
		helpTeamPath,
		helpAgentPath,
		knowledgeIndexPath,
		defaultSettingsPath,
	} {
		require.FileExists(t, filepath.Join(root, rel), rel)
	}
	// init and a serving bootstrap write the same preset: one workspace shape to
	// learn, not two that drift.
	flow, err := os.ReadFile(filepath.Join(root, defaultFlowPath))
	require.NoError(t, err)
	require.Equal(t, helpFlowPreset, string(flow))

	// What init writes has to load: the entry, the Agent the entry names, and the
	// REPL switch the built-in meta Agent needs when the user calls @meta.
	config.InvalidateSettingsCache()
	t.Chdir(root)
	defs, err := config.NewConfigLoader(".").LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: filepath.Join(".agents", "flows", "default.yml"),
	})
	require.NoError(t, err)
	require.Equal(t, "help", defs.Flow.EntryTeamID)
	require.Contains(t, defs.Agents, "help")
	// meta is a declared collaborator, not just an entrance: the preset has to
	// let help hand configuration work to it, and the Team tool refuses a
	// user_only binding.
	require.False(t, defs.Flow.Teams["meta"].UserOnly, "help reaches meta through the Team tool")
	require.True(t, defs.Script.Enabled)

	// The preset is a personal assistant: it is told where long-term notes live
	// and that configuration work goes to meta instead of being pushed back at
	// the user.
	solo := defs.Agents["help"]
	require.Contains(t, solo.Tools.Builtin, "Team")
	require.Contains(t, solo.Body, ".agents/knowledge/")
	require.Contains(t, solo.Body, "subagent_type 填 meta")
	require.NoDirExists(t, filepath.Join(root, ".agents/skills"),
		"built-in skills live in the binary; installing a copy would be a second version of the same text")
}

// Running it twice keeps what is there: init is also the repair command.
func TestInitKeepsExistingFiles(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, runInit([]string{root}, io.Discard))

	agent := filepath.Join(root, helpAgentPath)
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

// The guide is printed before anything is written, and it names the one thing
// left to do: configure a model, then start the server.
func TestInitPrintsGuideBeforeWriting(t *testing.T) {
	root := t.TempDir()
	var buf bytes.Buffer
	require.NoError(t, runInit([]string{root}, &buf))
	out := buf.String()

	guide := strings.Index(out, ".agents/models.json")
	created := strings.Index(out, "created  .agents/flows/default.yml")
	require.GreaterOrEqual(t, guide, 0, "guide names models.json")
	require.GreaterOrEqual(t, created, 0, "file report is still printed")
	require.Less(t, guide, created, "guide comes before the file report")
	require.Contains(t, out, "heron --serve")
	require.NotContains(t, out, "--serve --port")
	require.Contains(t, out, "deepseek-v4.1-flash")
	require.Contains(t, out, "${DEEPSEEK_API_KEY}")

	// The preset list comes from workspacePreset, so the guide cannot drift.
	for _, file := range workspacePreset {
		require.Contains(t, out[:created], file.path)
	}
}
