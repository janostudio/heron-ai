package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// writeAgentOverrideProject writes a minimal project whose agent definition can
// be overridden from settings.json.
func writeAgentOverrideProject(t *testing.T, settings string) string {
	t.Helper()
	root := t.TempDir()
	agentsDir := filepath.Join(root, ".agents", "agents")
	teamsDir := filepath.Join(root, ".agents", "teams")
	flowsDir := filepath.Join(root, ".agents", "flows")
	skillsDir := filepath.Join(root, ".agents", "skills", "style-guide")
	for _, dir := range []string{agentsDir, teamsDir, flowsDir, skillsDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "SKILL.md"), []byte(`---
name: style-guide
description: House style rules
---
Follow the style guide.
`), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(flowsDir, "default.yml"), []byte(`
id: override-flow
entry: default
teams:
  default:
    team: default-team
    inputs:
      user_message: true
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(teamsDir, "default.yml"), []byte(`
id: default-team
calls:
  assistant:
    type: agent
    agent: assistant
    output:
      record: Reply
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(agentsDir, "assistant.md"), []byte(`---
name: assistant
persona:
  role: assistant
  goal: answer
model:
  provider: openai
  model: gpt-4o-mini
tools:
  builtin: [Read, Grep]
skills: [style-guide]
---
Answer.
`), 0o644))
	if settings != "" {
		require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "settings.json"), []byte(settings), 0o644))
	}
	return root
}

func loadOverrideProject(t *testing.T, root string) *types.Definitions {
	t.Helper()
	definitions, err := NewConfigLoader(root).LoadDefinitions(context.Background(), DefinitionsLoadRequest{
		FlowPath: filepath.Join(root, ".agents", "flows", "default.yml"),
	})
	require.NoError(t, err)
	return definitions
}

func TestAgentOverrideReplacesOnlyTheFieldsItSets(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {
	    "assistant": {
	      "model": {"model": "claude-sonnet-5"},
	      "tools": {"builtin": ["Read"]}
	    }
	  }
	}`)

	agent := loadOverrideProject(t, root).Agents["assistant"]

	require.Equal(t, "claude-sonnet-5", agent.Model.Model)
	require.Equal(t, "openai", agent.Model.Provider, "a field the override omits keeps the file value")
	require.Equal(t, []string{"Read"}, agent.Tools.Builtin, "a list is replaced, not appended to")
	require.Equal(t, []string{"style-guide"}, agent.Skills, "unrelated sections are untouched")
	require.Equal(t, "answer", agent.Persona.Goal)
}

func TestAgentOverrideWildcardAppliesToEveryAgentBeforeNamedEntries(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {
	    "*": {"model": {"model": "gpt-4o-mini-baseline"}},
	    "assistant": {"model": {"model": "claude-sonnet-5"}}
	  }
	}`)
	// A second agent that only inherits the wildcard.
	agentsDir := filepath.Join(root, ".agents", "agents", "bystander")
	require.NoError(t, os.MkdirAll(agentsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentsDir, "AGENT.md"), []byte(`---
name: bystander
persona:
  role: reviewer
model:
  model: gpt-4o-mini
---
Review.
`), 0o644))

	definitions := loadOverrideProject(t, root)

	require.Equal(t, "claude-sonnet-5", definitions.Agents["assistant"].Model.Model)
	require.Equal(t, "gpt-4o-mini-baseline", definitions.Agents["bystander"].Model.Model,
		"the wildcard is what makes a whole deployment switch model at once")
}

func TestAgentOverrideNullClearsAField(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {"assistant": {"skills": null}}
	}`)

	agent := loadOverrideProject(t, root).Agents["assistant"]
	require.Empty(t, agent.Skills)
	require.Equal(t, "gpt-4o-mini", agent.Model.Model, "clearing one field must not disturb the rest")
}

func TestAgentOverrideRejectsUnknownAgent(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {"assistent": {"model": {"model": "claude-sonnet-5"}}}
	}`)

	_, err := NewConfigLoader(root).LoadDefinitions(context.Background(), DefinitionsLoadRequest{
		FlowPath: filepath.Join(root, ".agents", "flows", "default.yml"),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "overrides an unknown agent")
}

func TestAgentOverrideRejectsRename(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {"assistant": {"name": "renamed"}}
	}`)

	_, err := NewConfigLoader(root).LoadDefinitions(context.Background(), DefinitionsLoadRequest{
		FlowPath: filepath.Join(root, ".agents", "flows", "default.yml"),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "renames the agent")
}

// TestAgentOverrideIsValidatedAfterMerging covers the reason overrides apply
// before validation: a merged value that no hand-written file could produce
// must still be rejected.
func TestAgentOverrideIsValidatedAfterMerging(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {"assistant": {"loop": {"timeout": "5m"}}}
	}`)

	_, err := NewConfigLoader(root).LoadDefinitions(context.Background(), DefinitionsLoadRequest{
		FlowPath: filepath.Join(root, ".agents", "flows", "default.yml"),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no longer supported")
}

func TestAgentOverrideRejectsNonObjectPatch(t *testing.T) {
	root := writeAgentOverrideProject(t, `{
	  "agents": {"assistant": "claude-sonnet-5"}
	}`)

	_, err := NewConfigLoader(root).LoadDefinitions(context.Background(), DefinitionsLoadRequest{
		FlowPath: filepath.Join(root, ".agents", "flows", "default.yml"),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "agents.assistant")
}

func TestAgentOverrideWithoutAgentsSectionKeepsDefinitions(t *testing.T) {
	root := writeAgentOverrideProject(t, `{"runtime": {"max_agent_rounds": 7}}`)

	agent := loadOverrideProject(t, root).Agents["assistant"]
	require.Equal(t, "gpt-4o-mini", agent.Model.Model)
	require.Equal(t, []string{"Read", "Grep"}, agent.Tools.Builtin)
}
