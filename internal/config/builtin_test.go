package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The engine ships a Team for questions about a Flow's own configuration, and a
// workspace does not have to declare it.
func TestBuiltinTeamsAreMerged(t *testing.T) {
	teams, err := mergeBuiltinTeams(map[string]types.Team{})

	require.NoError(t, err)
	require.Contains(t, teams, metaTeamID)
	require.Equal(t, "builtin", teams[metaTeamID].Source)
}

// A workspace that wants its own version of a built-in Team says so by shipping
// one under the same name.
func TestWorkspaceTeamOverridesBuiltin(t *testing.T) {
	local := types.Team{ID: metaTeamID, Goal: "local version"}
	teams, err := mergeBuiltinTeams(map[string]types.Team{metaTeamID: local})

	require.NoError(t, err)
	require.Equal(t, "local version", teams[metaTeamID].Goal)
	require.Empty(t, teams[metaTeamID].Source)
}

// A built-in Agent may name a Skill the workspace has not installed. That is not
// the workspace's fault, so the reference is dropped and the Agent stays usable
// rather than failing the whole load.
func TestBuiltinAgentDropsUninstalledSkill(t *testing.T) {
	agents, err := mergeBuiltinAgents(map[string]types.AgentConfig{}, map[string]types.Skill{})

	require.NoError(t, err)
	require.Contains(t, agents, "meta")
	require.Empty(t, agents["meta"].Skills)

	installed, err := mergeBuiltinAgents(map[string]types.AgentConfig{}, map[string]types.Skill{
		"heron-meta": {Name: "heron-meta"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"heron-meta"}, installed["meta"].Skills)
}

// The binding has to exist for the runtime to resolve a target, and it has to be
// user_only so no Team can dispatch to it.
func TestBuiltinBindingIsInjectedAsUserOnly(t *testing.T) {
	teams, err := mergeBuiltinTeams(map[string]types.Team{})
	require.NoError(t, err)

	flow := ensureBuiltinBindings(types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams:       map[string]types.FlowTeamBinding{"desk": {ID: "desk", TeamID: "desk-team"}},
	}, teams)

	binding, ok := flow.Teams[metaTeamID]
	require.True(t, ok)
	require.True(t, binding.UserOnly)
	require.True(t, binding.Builtin)
	require.True(t, binding.Inputs.UserMessage)
	require.Equal(t, metaTeamID, binding.TeamID)
}

// A Flow that already binds the Team keeps its own binding: re-injecting would
// overwrite what the workspace declared.
func TestBuiltinBindingDoesNotOverwriteExisting(t *testing.T) {
	teams, err := mergeBuiltinTeams(map[string]types.Team{})
	require.NoError(t, err)

	declared := types.FlowTeamBinding{ID: metaTeamID, TeamID: metaTeamID, CanActivate: []string{"desk"}}
	flow := ensureBuiltinBindings(types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]types.FlowTeamBinding{
			"desk":     {ID: "desk", TeamID: "desk-team"},
			metaTeamID: declared,
		},
	}, teams)

	require.Equal(t, []string{"desk"}, flow.Teams[metaTeamID].CanActivate)
	require.False(t, flow.Teams[metaTeamID].Builtin)
}

// A workspace with its own meta Team definition keeps it, and no binding is
// injected for a Team the engine does not ship in this build.
func TestNoBindingWhenTeamIsNotBuiltin(t *testing.T) {
	flow := ensureBuiltinBindings(types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams:       map[string]types.FlowTeamBinding{"desk": {ID: "desk", TeamID: "desk-team"}},
	}, map[string]types.Team{"desk-team": {ID: "desk-team"}})

	require.Len(t, flow.Teams, 1)
}
