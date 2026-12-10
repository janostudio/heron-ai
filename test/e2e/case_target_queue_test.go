//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// A message aimed at a Team whose dependency is being produced by the running
// turn is accepted, not refused: the mailbox exists for exactly this. It waits,
// is not steered into the running Agent loop, and then runs at the Team it named
// once that dependency has published.
func TestTargetQueuedWhileBusyRunsAtNamedTeam(t *testing.T) {
	judge(t, "I-TARGET-5", "queue")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-TARGET-5", fixture: "target"})
	e.Mock.script(
		step{match: []string{"You are the front desk"}, text: "plan ready", delay: 1500 * time.Millisecond},
		step{match: []string{"You are the worker"}, text: "work done", repeat: true},
	)

	created, status, err := e.do(http.MethodPost, "/api/sessions", map[string]any{})
	if err != nil || status != http.StatusOK {
		t.Fatalf("create session: status=%d err=%v", status, err)
	}
	var session turnResult
	if err := json.Unmarshal(created, &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	// The first turn occupies the session for as long as the mock delays.
	pending := e.runTurnAsync(map[string]any{"input": "make a plan", "flow_session_id": session.Session.ID})
	waitForTeamTurn(t, e.Root, session.Session.ID, "desk", 5*time.Second)

	body, queuedStatus, err := e.do(http.MethodPost, "/api/sessions/"+session.Session.ID+"/events",
		map[string]any{"input": "@work why did it stop"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if queuedStatus != http.StatusAccepted {
		t.Fatalf("submit: status=%d body=%s", queuedStatus, truncate(string(body), 300))
	}
	var accepted map[string]any
	if err := json.Unmarshal(body, &accepted); err != nil {
		t.Fatalf("decode submit: %v", err)
	}
	if accepted["queued"] != true {
		t.Fatalf("a message sent mid-turn must be queued, got %v", accepted)
	}
	if accepted["steered"] == true {
		t.Fatalf("an aimed message must not be steered into the running turn")
	}

	if outcome := <-pending; outcome.Err != nil {
		t.Fatalf("first turn: %v", outcome.Err)
	}

	// The queued message runs when the first turn ends — a second turn, at work.
	waitForTeamTurn(t, e.Root, session.Session.ID, "work", 15*time.Second)

	turns := teamTurns(t, e.Root, session.Session.ID)
	if len(turns) < 2 || turns[0] != "desk" || turns[1] != "work" {
		t.Fatalf("team turns %v, want the queued turn to run at work after desk published its plan", turns)
	}
}

// waitForTeamTurn blocks until a team turn started at the named binding.
func waitForTeamTurn(t *testing.T, root, sessionID, team string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, seen := range teamTurns(t, root, sessionID) {
			if seen == team {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no team turn at %q within %v; turns so far: %v", team, timeout, teamTurns(t, root, sessionID))
		}
		time.Sleep(50 * time.Millisecond)
	}
}
