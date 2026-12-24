//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// teamTurns lists the Flow-local binding each team turn started at, in order.
func teamTurns(t *testing.T, root, sessionID string) []string {
	t.Helper()
	var out []string
	for _, ev := range readSession(t, root, sessionID) {
		if ev.Type != "session.team_turn.started" {
			continue
		}
		payload, _ := ev.Raw["payload"].(map[string]any)
		turn, _ := payload["team_turn"].(map[string]any)
		team, _ := turn["team_id"].(string)
		out = append(out, team)
	}
	return out
}

// sessionText is the raw session files joined, for assertions about a message
// that has no dedicated field (a tool error the model was shown, for instance).
func sessionText(t *testing.T, root, sessionID string) string {
	t.Helper()
	var all strings.Builder
	for _, name := range []string{"flow.jsonl", "team.jsonl", "agent.jsonl"} {
		data, err := os.ReadFile(filepath.Join(root, ".agents", "data", "sessions", sessionID, name))
		if err != nil {
			continue
		}
		all.Write(data)
	}
	return all.String()
}

// Addressing the entry Team by name must behave exactly like not naming one:
// "@name" chooses where a turn starts, nothing else.
func TestTargetEntryByNameEqualsPlain(t *testing.T) {
	judge(t, "I-TARGET-1", "http")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-TARGET-1", fixture: "target"})
	e.Mock.script(step{match: []string{"You are the front desk"}, text: "front desk here", repeat: true})

	plain := e.runTurn(map[string]any{"input": "hello"})
	requireIdle(t, plain)

	named := e.runTurn(map[string]any{"input": "@desk hello"})
	requireIdle(t, named)

	plainTurns := teamTurns(t, e.Root, plain.Session.ID)
	namedTurns := teamTurns(t, e.Root, named.Session.ID)

	if len(plainTurns) != 1 || plainTurns[0] != "desk" {
		t.Fatalf("plain turn started at %v, want [desk]", plainTurns)
	}
	if len(namedTurns) != 1 || namedTurns[0] != "desk" {
		t.Fatalf("@desk turn started at %v, want [desk]", namedTurns)
	}
}

// A Team that publishes nothing yet cannot be started: the answer says what is
// missing, and nothing was run.
func TestTargetRejectsUnmetDependency(t *testing.T) {
	judge(t, "I-TARGET-2", "http")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-TARGET-2", fixture: "target"})
	e.Mock.script(step{match: []string{"You are the worker"}, text: "never runs", repeat: true})
	e.Mock.script(step{match: []string{"You are the front desk"}, text: "never runs either"})

	// An existing session, because the refusal is about the message rather than
	// about creating a conversation.
	created, status, err := e.do(http.MethodPost, "/api/sessions", map[string]any{})
	if err != nil || status != http.StatusOK {
		t.Fatalf("create session: status=%d err=%v", status, err)
	}
	var session turnResult
	if err := json.Unmarshal(created, &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	body, status, err := e.do(http.MethodPost, "/api/sessions/"+session.Session.ID+"/turns?wait=1", map[string]any{
		"input": "@work hello",
	})
	if err != nil {
		t.Fatalf("POST /api/run: %v", err)
	}
	if status != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", status, truncate(string(body), 300))
	}
	if !strings.Contains(string(body), "Plan") {
		t.Fatalf("the refusal must name the missing record: %s", truncate(string(body), 300))
	}
	if turns := teamTurns(t, e.Root, session.Session.ID); len(turns) != 0 {
		t.Fatalf("a refused target ran %v", turns)
	}
}

// After the dependency has published, the same target runs — and it runs at the
// Team that was named, not at the entry.
func TestTargetRunsOnceDependencyIsMet(t *testing.T) {
	judge(t, "I-TARGET-3", "http")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-TARGET-3", fixture: "target"})
	e.Mock.script(step{match: []string{"You are the front desk"}, text: "plan ready"})
	e.Mock.script(step{match: []string{"You are the worker"}, text: "work done"})

	first := e.runTurn(map[string]any{"input": "make a plan"})
	if turns := teamTurns(t, e.Root, first.Session.ID); len(turns) != 1 || turns[0] != "desk" {
		t.Fatalf("first turn started at %v, want [desk]", turns)
	}

	second := e.runTurn(map[string]any{"input": "@work go", "flow_session_id": first.Session.ID})
	if turns := teamTurns(t, e.Root, second.Session.ID); len(turns) != 2 || turns[1] != "work" {
		t.Fatalf("second turn started at %v, want [desk work]", turns)
	}
}

// A Team that only a person may start is not reachable through the Team tool,
// however the model names it.
func TestTargetUserOnlyTeamRefusesTeamTool(t *testing.T) {
	judge(t, "I-TARGET-4", "tool")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-TARGET-4", fixture: "target"})
	// One script, two steps: script() replaces the queue, so two calls would keep
	// only the second and the tool call would never be issued.
	e.Mock.script(
		step{
			match: []string{"You are the caller"},
			text:  "handing it over",
			toolCalls: []mockToolCall{{
				ID:   "call-1",
				Name: "Team",
				Args: map[string]any{
					"description":   "ask the entrance",
					"prompt":        "answer this",
					"subagent_type": "entrance",
				},
			}},
		},
		step{match: []string{"You are the caller"}, text: "the entrance refused"},
	)

	result := e.runTurn(map[string]any{"input": "@caller hand this to the entrance"})

	if turns := teamTurns(t, e.Root, result.Session.ID); len(turns) != 1 || turns[0] != "caller" {
		t.Fatalf("team turns %v: the user_only team must not run", turns)
	}
	// The Team tool is asynchronous: the refusal lands when the dispatched task
	// runs, which is after the calling turn has answered. The durable task record
	// is where that outcome is kept, so poll it rather than assume an ordering the
	// engine never promised.
	deadline := time.Now().Add(5 * time.Second)
	refused := false
	for {
		for _, request := range e.Mock.requests() {
			text := requestText(request)
			if strings.Contains(text, "not reachable") || strings.Contains(text, "only accepts a turn started by a person") {
				refused = true
				break
			}
		}
		if refused {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the refusal reason never reached the caller model; messages=%s", e.Mock.summary())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if strings.Contains(sessionText(t, e.Root, result.Session.ID), `"team_id": "entrance"`) {
		t.Fatalf("the user_only team was started by the Team tool")
	}
}

// requireIdle asserts the turn finished and left the session ready for the next
// message: that is what "the person asked and got an answer" looks like.
func requireIdle(t *testing.T, result turnResult) {
	t.Helper()
	if result.Session.Status != "idle" {
		encoded, _ := json.Marshal(result.Session.Status)
		t.Fatalf("session status %s, want \"idle\" (reply %q)", encoded, truncate(result.Reply, 120))
	}
}

// taskText is the durable task records joined, for assertions about an
// asynchronous tool outcome that has no event of its own.
func taskText(t *testing.T, root string) string {
	t.Helper()
	var all strings.Builder
	for _, record := range taskRecords(t, root) {
		encoded, err := json.Marshal(record)
		if err != nil {
			continue
		}
		all.Write(encoded)
	}
	return all.String()
}
