package types

import (
	"strings"
	"testing"
)

// userOnlyFixture is a Flow whose "assistant" binding is a person-started
// entrance; the other bindings are ordinary collaborators.
func userOnlyFixture() (Flow, map[string]Team) {
	flow := Flow{
		ID:          "demo",
		EntryTeamID: "desk",
		Teams: map[string]FlowTeamBinding{
			"desk":      {ID: "desk", TeamID: "desk-team", CanActivate: []string{"work"}},
			"work":      {ID: "work", TeamID: "work-team"},
			"assistant": {ID: "assistant", TeamID: "assistant-team", UserOnly: true},
		},
	}
	teams := map[string]Team{
		"desk-team":      {ID: "desk-team", Calls: map[string]Call{"say": {ID: "say", Type: CallAgent, AgentID: "a"}}},
		"work-team":      {ID: "work-team", Calls: map[string]Call{"say": {ID: "say", Type: CallAgent, AgentID: "a"}}},
		"assistant-team": {ID: "assistant-team", Calls: map[string]Call{"say": {ID: "say", Type: CallAgent, AgentID: "a"}}},
	}
	return flow, teams
}

func TestFlowValidateAcceptsUserOnlyBinding(t *testing.T) {
	flow, teams := userOnlyFixture()

	if err := flow.ValidateWithTeams(teams); err != nil {
		t.Fatalf("a user_only binding that nothing routes to must load: %v", err)
	}
}

// A can_activate edge is what makes a Team reachable without a person, so an
// entrance must never appear in one.
func TestFlowValidateRejectsUserOnlyInCanActivate(t *testing.T) {
	flow, teams := userOnlyFixture()
	desk := flow.Teams["desk"]
	desk.CanActivate = []string{"work", "assistant"}
	flow.Teams["desk"] = desk

	err := flow.ValidateWithTeams(teams)

	if err == nil || !strings.Contains(err.Error(), "can_activate") {
		t.Fatalf("expected a can_activate rejection, got %v", err)
	}
}

// The same holds for fixed routing: on_proceed names the next executors, and one
// of them cannot be a Team that only a person may start.
func TestFlowValidateRejectsUserOnlyInOnProceed(t *testing.T) {
	flow, teams := userOnlyFixture()
	work := flow.Teams["work"]
	work.OnProceed = &Route{Teams: []string{"assistant"}}
	flow.Teams["work"] = work

	err := flow.ValidateWithTeams(teams)

	if err == nil || !strings.Contains(err.Error(), "routes to user_only") {
		t.Fatalf("expected an on_proceed rejection, got %v", err)
	}
}

// Record-driven routes are the same edge with a value in front of it.
func TestFlowValidateRejectsUserOnlyInRoutes(t *testing.T) {
	flow, teams := userOnlyFixture()
	work := flow.Teams["work"]
	work.OnProceed = &Route{
		FromRecord: "Verdict",
		Routes:     map[string][]string{"yes": {"assistant"}},
		Default:    []string{"desk"},
	}
	flow.Teams["work"] = work

	err := flow.ValidateWithTeams(teams)

	if err == nil || !strings.Contains(err.Error(), "routes to user_only") {
		t.Fatalf("expected a routes rejection, got %v", err)
	}
}

// The entry is reached only by a person already, so the flag there is noise that
// suggests it does something.
func TestFlowValidateRejectsUserOnlyOnEntry(t *testing.T) {
	flow, teams := userOnlyFixture()
	desk := flow.Teams["desk"]
	desk.UserOnly = true
	flow.Teams["desk"] = desk

	err := flow.ValidateWithTeams(teams)

	if err == nil || !strings.Contains(err.Error(), "drop the flag") {
		t.Fatalf("expected an entry rejection, got %v", err)
	}
}
