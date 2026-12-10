package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func configToolFixture() *ConfigTool {
	defs := &types.Definitions{
		Flow: types.Flow{
			ID:          "demo",
			EntryTeamID: "desk",
			Teams: map[string]types.FlowTeamBinding{
				"desk": {ID: "desk", TeamID: "desk-team", CanActivate: []string{"work"}},
				"meta": {ID: "meta", TeamID: "meta-team", UserOnly: true, Builtin: true,
					Inputs: types.InputSpec{UserMessage: true}},
			},
		},
		Teams: map[string]types.Team{
			"desk-team": {
				ID:   "desk-team",
				Goal: "answer the first question",
				Calls: map[string]types.Call{
					"answer": {ID: "answer", Type: types.CallAgent, AgentID: "assistant",
						Inputs: types.InputSpec{UserMessage: true}},
				},
			},
			"meta-team": {ID: "meta-team", Source: "builtin"},
		},
		Agents: map[string]types.AgentConfig{
			"assistant": {Name: "assistant", Body: "you answer questions",
				Model: types.ModelConfig{Model: "stub", APIKey: "secret-key"},
				Tools: types.ToolConfig{Builtin: []string{"Read"}}},
		},
	}
	return NewConfigTool(types.NewDefinitionStore(defs, "", ""))
}

// The default answer is the graph: it is the smallest one that still explains
// where a turn can go.
func TestConfigToolDefaultsToFlowGraph(t *testing.T) {
	result, err := configToolFixture().Execute(context.Background(), map[string]any{})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"flow": "demo"`)
	require.Contains(t, result.Content, `"binding": "desk"`)
	require.Contains(t, result.Content, `"can_activate": [`)
	require.NotContains(t, result.Content, "you answer questions", "the graph alone must not drag in prompts")
}

// The binding the engine adds has to be visible as such: a Team nobody declared
// otherwise looks like a typo in the flow file.
func TestConfigToolMarksBuiltinAndUserOnlyBindings(t *testing.T) {
	result, err := configToolFixture().Execute(context.Background(), map[string]any{"section": "flow"})
	require.NoError(t, err)

	require.Contains(t, result.Content, `"user_only": true`)
	require.Contains(t, result.Content, `"builtin": true`)
}

// The Agent section is where a diagnostic answer comes from, and it must carry
// the prompt text — but never a credential.
func TestConfigToolAgentsSectionOmitsCredentials(t *testing.T) {
	result, err := configToolFixture().Execute(context.Background(), map[string]any{"section": "agents"})
	require.NoError(t, err)

	require.Contains(t, result.Content, "you answer questions")
	require.Contains(t, result.Content, `"model": "stub"`)
	require.NotContains(t, result.Content, "secret-key")
}

// A single name narrows the answer instead of returning the whole tree.
func TestConfigToolNarrowsByName(t *testing.T) {
	result, err := configToolFixture().Execute(context.Background(), map[string]any{
		"section": "agents",
		"name":    "assistant",
	})
	require.NoError(t, err)
	require.Contains(t, result.Content, "you answer questions")
}

func TestConfigToolRejectsUnknownSection(t *testing.T) {
	result, err := configToolFixture().Execute(context.Background(), map[string]any{"section": "secrets"})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "unknown section")
}

// A tool that reports a stale tree is worse than no tool, so the answer comes
// from the store rather than from whatever was loaded at startup.
func TestConfigToolReadsThePublishedSnapshot(t *testing.T) {
	tool := configToolFixture()
	defs := tool.store.Snapshot()
	defs.Flow.EntryTeamID = "work"
	defs.Flow.Teams["work"] = types.FlowTeamBinding{ID: "work", TeamID: "desk-team"}
	tool.store.Swap(defs)

	result, err := tool.Execute(context.Background(), map[string]any{"section": "flow"})
	require.NoError(t, err)
	require.True(t, strings.Contains(result.Content, `"entry": "work"`))
}
