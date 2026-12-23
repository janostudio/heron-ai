package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Built-in skills are parsed from the binary: no workspace copy is involved,
// and Path is the virtual path the file tools resolve, not a disk location.
func TestLoadBuiltinSkillsFromBinary(t *testing.T) {
	skills, err := loadBuiltinSkills()
	require.NoError(t, err)
	require.NotEmpty(t, skills)

	meta, ok := skills["heron-meta"]
	require.True(t, ok, "heron-meta ships with the engine")
	require.Equal(t, "builtin", meta.Source)
	require.Equal(t, "heron://skills/heron-meta/SKILL.md", meta.Path)
	require.NotEmpty(t, meta.Description)
	require.NotEmpty(t, meta.Body)
	require.Contains(t, meta.Body, "references/tune.md")
}

// A declared script is checked against the tree the skill actually ships in.
// A path that is not there must fail loading rather than fail at run time.
func TestLoadBuiltinSkillsValidatesScripts(t *testing.T) {
	err := validateBuiltinSkillScripts("heron-meta", []string{"scripts/inspect.sh"})
	require.NoError(t, err)

	err = validateBuiltinSkillScripts("heron-meta", []string{"scripts/missing.sh"})
	require.ErrorContains(t, err, "does not exist")

	err = validateBuiltinSkillScripts("heron-meta", []string{"../agents/meta/AGENT.md"})
	require.ErrorContains(t, err, "escapes")
}

// A built-in Agent keeps every Skill it declares, with nothing installed in the
// workspace. This is the case that used to drop the references and leave the
// Agent without its instructions.
func TestBuiltinAgentKeepsBuiltinSkillsOnEmptyWorkspace(t *testing.T) {
	skills, err := loadBuiltinSkills()
	require.NoError(t, err)

	agents, err := mergeBuiltinAgents(map[string]types.AgentConfig{}, skills)
	require.NoError(t, err)

	meta, ok := agents["meta"]
	require.True(t, ok)
	require.Equal(t, "builtin", meta.Source)
	require.ElementsMatch(t,
		[]string{"heron-ai-config", "heron-meta", "heron-prompt", "heron-eval", "find-skills", "skill-creator"},
		meta.Skills)
}
