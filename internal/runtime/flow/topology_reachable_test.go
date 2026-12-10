package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Reachability decides which bindings belong in a picture of how work flows.
// An entrance that nothing routes to is reachable only by naming it, so it is
// not part of that picture.
func TestReachableBindingsFollowsBothKindsOfEdge(t *testing.T) {
	flow := types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]types.FlowTeamBinding{
			"desk": {ID: "desk", TeamID: "desk-team", CanActivate: []string{"work"}},
			"work": {ID: "work", TeamID: "work-team", OnProceed: &types.Route{Teams: []string{"desk"}}},
			// Reached only through a record verdict, which is still an edge.
			"review": {ID: "review", TeamID: "review-team",
				OnProceed: &types.Route{FromRecord: "Verdict", Routes: map[string][]string{"redo": {"work"}}}},
			// An entrance: nothing routes to it.
			"meta": {ID: "meta", TeamID: "meta-team", UserOnly: true, Builtin: true},
		},
	}

	reachable := reachableBindings(flow)

	require.True(t, reachable["desk"])
	require.True(t, reachable["work"])
	require.False(t, reachable["review"], "a binding nobody can activate is an entrance")
	require.False(t, reachable["meta"], "the built-in entrance is not part of the flow picture")
}

func TestReachableBindingsCoversVerdictRoutes(t *testing.T) {
	flow := types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]types.FlowTeamBinding{
			"desk": {ID: "desk", TeamID: "desk-team",
				OnProceed: &types.Route{FromRecord: "Verdict", Routes: map[string][]string{"fix": {"fixer"}}, Default: []string{"desk"}}},
			"fixer": {ID: "fixer", TeamID: "fixer-team"},
		},
	}

	reachable := reachableBindings(flow)

	require.True(t, reachable["fixer"], "a verdict route is an edge like any other")
}

// A Flow with no entry binding, or an edge naming a Team the Flow does not bind,
// must terminate rather than loop or panic.
func TestReachableBindingsIsTotal(t *testing.T) {
	require.Empty(t, reachableBindings(types.Flow{ID: "empty"}))

	flow := types.Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]types.FlowTeamBinding{
			"desk": {ID: "desk", TeamID: "desk-team", CanActivate: []string{"ghost", "desk"}},
		},
	}
	reachable := reachableBindings(flow)
	require.True(t, reachable["desk"])
	require.False(t, reachable["ghost"])
}

// The flag has to reach the wire, because the client decides what to draw from
// it: a picture of where work flows must not include an entrance.
func TestTopologyMarksUnreachableEntrance(t *testing.T) {
	defs := twoInstanceDefinitions()
	defs.Flow.Teams["meta"] = types.FlowTeamBinding{
		ID: "meta", TeamID: "meta-team", UserOnly: true, Builtin: true,
	}
	defs.Teams["meta-team"] = types.Team{ID: "meta-team"}

	fileStore := storage.NewFileStore(t.TempDir())
	rt := newTestRuntime(defs, &fakeTeamRuntime{}, storage.NewJSONLSessionWriter(fileStore), nil)

	topology, err := rt.Topology(context.Background(), "")
	require.NoError(t, err)

	byName := make(map[string]types.TopologyTeam, len(topology.Teams))
	for _, team := range topology.Teams {
		byName[team.Name] = team
	}
	require.True(t, byName["desk"].Reachable)
	require.True(t, byName["work"].Reachable)
	require.False(t, byName["meta"].Reachable,
		"an entrance nothing routes to is reachable only by name, so the graph must not draw it as a step")
}
