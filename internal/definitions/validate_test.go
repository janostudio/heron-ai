package definitions

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The message reaches a person who asked an agent to write the definition, so it
// has to say which file to look at and which of the three things to change.
func TestMissingSkillMessageNamesTheFileAndTheFix(t *testing.T) {
	err := checkAgentSpecSupport(
		types.AgentConfig{Name: "story", Skills: []string{"heron-ai-config"}},
		map[string]types.Skill{},
		nil,
	)
	require.Error(t, err)
	message := err.Error()
	require.Contains(t, message, `agent "story" references missing skill "heron-ai-config"`)
	require.Contains(t, message, "agents/story/AGENT.md")
	require.Contains(t, message, ".agents/skills/heron-ai-config/SKILL.md")
	require.Contains(t, message, "name:")
}
