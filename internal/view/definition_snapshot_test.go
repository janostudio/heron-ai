package view

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// configDefinitions builds a tree with one Team bound to one Flow entry and one
// Agent that declares its own endpoint and credential.
func configDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID: "flow-a",
			Teams: map[string]types.FlowTeamBinding{
				"solo": {ID: "solo", TeamID: "default-team", Lifecycle: types.TeamLifecycleIsolated},
			},
		},
		Teams: map[string]types.Team{
			"default-team": {
				ID: "default-team",
				Calls: map[string]types.Call{
					"work": {ID: "work", Type: types.CallAgent, AgentID: "assistant"},
				},
			},
		},
		Agents: map[string]types.AgentConfig{
			"assistant": {
				Name: "assistant",
				Model: types.ModelConfig{
					Model:   "gpt-4o-mini",
					APIKey:  "sk-must-not-leak",
					BaseURL: "https://api.example.com/v1",
				},
				Tools: types.ToolConfig{Builtin: []string{"Read", "Grep"}},
			},
		},
	}
}

func setDefinitions(handler *Handler, definitions *types.Definitions) {
	handler.SetDefinitionStore(types.NewDefinitionStore(definitions, "", ""))
}

func TestHandleConfigReportsTeamsWithTheirBindings(t *testing.T) {
	handler := newConfigFixture(t)
	setDefinitions(handler, configDefinitions())

	body := getConfig(t, handler)

	teams, ok := body["teams"].([]any)
	require.True(t, ok)
	require.Len(t, teams, 1)

	team := teams[0].(map[string]any)
	require.Equal(t, "default-team", team["name"])
	require.Equal(t, "default-team", team["id"])

	bindings, ok := team["bindings"].([]any)
	require.True(t, ok)
	require.Len(t, bindings, 1)
	binding := bindings[0].(map[string]any)
	require.Equal(t, "solo", binding["alias"])
	// Lifecycle lives on the binding, not the Team: the page must read it there.
	require.Equal(t, "isolated", binding["lifecycle"])
}

func TestHandleConfigReportsAgentsWithoutCredentials(t *testing.T) {
	handler := newConfigFixture(t)
	setDefinitions(handler, configDefinitions())

	body := getConfig(t, handler)

	agents, ok := body["agents"].([]any)
	require.True(t, ok)
	require.Len(t, agents, 1)

	agent := agents[0].(map[string]any)
	require.Equal(t, "assistant", agent["name"])
	require.Equal(t, "AGENT.md", agent["model_source"])

	model, ok := agent["model"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "gpt-4o-mini", model["model"])
	require.NotContains(t, model, "api_key", "the credential must not leave the process")
	require.NotContains(t, model, "base_url", "the endpoint must not leave the process")
	require.NotContains(t, model, "models_url")

	tools, ok := agent["tools"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"Read", "Grep"}, tools["builtin"])
}

func TestHandleConfigAgentModelSourceFollowsSettingsOverride(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "settings.json"),
		[]byte(`{"agents": {"assistant": {"model": {"model": "claude-sonnet-5"}}}}`), 0o644))
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)

	handler := newConfigFixture(t)
	setDefinitions(handler, configDefinitions())

	agents := getConfig(t, handler)["agents"].([]any)
	agent := agents[0].(map[string]any)
	require.Equal(t, "settings.agents.assistant", agent["model_source"],
		"the page has to name where the running model came from, not where the file put it")
}

func TestHandleConfigAgentModelSourceWildcard(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "settings.json"),
		[]byte(`{"agents": {"*": {"model": {"model": "gpt-4o-mini"}}}}`), 0o644))
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)

	handler := newConfigFixture(t)
	setDefinitions(handler, configDefinitions())

	agent := getConfig(t, handler)["agents"].([]any)[0].(map[string]any)
	require.Equal(t, "settings.agents.*", agent["model_source"])
}

// TestHandleConfigOverrideWithoutModelKeepsTheFileSource guards the label against
// claiming an override that did not touch the model.
func TestHandleConfigOverrideWithoutModelKeepsTheFileSource(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "settings.json"),
		[]byte(`{"agents": {"assistant": {"tools": {"builtin": ["Read"]}}}}`), 0o644))
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)

	handler := newConfigFixture(t)
	setDefinitions(handler, configDefinitions())

	agent := getConfig(t, handler)["agents"].([]any)[0].(map[string]any)
	require.Equal(t, "AGENT.md", agent["model_source"])
}

// TestHandleConfigWithoutDefinitionsOmitsBothSections covers a handler built
// without a store: the page must not invent Teams or Agents.
func TestHandleConfigWithoutDefinitionsOmitsBothSections(t *testing.T) {
	body := getConfig(t, newConfigFixture(t))

	require.Nil(t, body["teams"])
	require.Nil(t, body["agents"])
}
