package types

import (
	"strings"
	"testing"
)

func isolatedRouteFixture() (Flow, map[string]Team) {
	flow := Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]FlowTeamBinding{
			"desk":   {ID: "desk", TeamID: "desk-team", CanActivate: []string{"worker"}},
			"worker": {ID: "worker", TeamID: "worker-team", Lifecycle: TeamLifecycleIsolated, Inputs: InputSpec{UserMessage: true}},
		},
	}
	teams := map[string]Team{
		"desk-team":   {ID: "desk-team", Calls: map[string]Call{"say": {ID: "say", Type: CallAgent, AgentID: "a"}}},
		"worker-team": {ID: "worker-team", Calls: map[string]Call{"say": {ID: "say", Type: CallAgent, AgentID: "a"}}},
	}
	return flow, teams
}

// An isolated Team only exists through a task dispatched with the Team tool;
// a route can never own its instance, so a flow that configures such an edge
// must fail at load rather than when the branch is taken.
func TestFlowValidateRejectsRouteToIsolatedTeam(t *testing.T) {
	flow, teams := isolatedRouteFixture()
	desk := flow.Teams["desk"]
	desk.OnProceed = &Route{Teams: []string{"worker"}}
	flow.Teams["desk"] = desk

	err := flow.ValidateWithTeams(teams)
	if err == nil || !strings.Contains(err.Error(), "isolated team") {
		t.Fatalf("expected a route-to-isolated rejection, got %v", err)
	}
}

func TestFlowValidateAcceptsIsolatedTeamInCanActivate(t *testing.T) {
	flow, teams := isolatedRouteFixture()
	if err := flow.ValidateWithTeams(teams); err != nil {
		t.Fatalf("can_activate naming an isolated team is the supported dispatch edge: %v", err)
	}
}
