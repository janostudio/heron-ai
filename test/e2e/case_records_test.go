//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// TestRecordsCarriedAcrossDispatchWithoutDeclaration proves a Flow record can
// travel with Team(records: [...]) even when the target Team declares no
// flow_records input: the worker's model request carries the carried record.
func TestRecordsCarriedAcrossDispatchWithoutDeclaration(t *testing.T) {
	judge(t, "I-RECORDS-1", "records")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RECORDS-1", fixture: "records"})
	e.Mock.script(
		step{match: []string{"You are the desk"}, text: "plan ready"},
		step{
			match: []string{"You are the desk"},
			toolCalls: []mockToolCall{{
				ID:   "call_team_1",
				Name: "Team",
				Args: map[string]any{
					"subagent_type": "worker",
					"prompt":        "use the plan",
					"description":   "hand over",
					"records":       []any{"Plan"},
				},
			}},
		},
		step{match: []string{"You are the desk"}, text: "handed over", repeat: true},
		step{match: []string{"You are the worker"}, text: "worker done", repeat: true},
	)

	first := e.runTurn(map[string]any{"input": "make a plan"})
	if reply := strings.TrimSpace(first.Reply); !strings.Contains(reply, "plan ready") {
		t.Fatalf("first turn reply=%q; want plan ready", reply)
	}

	e.runTurn(map[string]any{"flow_session_id": first.Session.ID, "input": "@desk hand the plan to worker"})

	deadline := time.Now().Add(20 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		for _, request := range e.Mock.requests() {
			text := requestText(request)
			if !strings.Contains(text, "You are the worker") {
				continue
			}
			found = true
			if !strings.Contains(text, "plan ready") {
				t.Fatalf("worker request does not carry the Plan record: %s", truncate(text, 1600))
			}
		}
		if found {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !found {
		t.Fatalf("worker never ran after records dispatch; requests=%s", e.Mock.summary())
	}
}

// TestListTeamsExposesOutputDescription proves a Team's output.description is
// visible to the model through ListTeams alongside produces.
func TestListTeamsExposesOutputDescription(t *testing.T) {
	judge(t, "I-RECORDS-2", "records")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RECORDS-2", fixture: "records"})
	e.Mock.script(
		toolStep("ListTeams", map[string]any{}),
		textStep("listed"),
	)

	e.runTurn(map[string]any{"input": "list the teams"})

	deadline := time.Now().Add(10 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		for _, request := range e.Mock.requests() {
			text := requestText(request)
			if strings.Contains(text, "answer(一句话答复)") && strings.Contains(text, "WorkerReply") {
				found = true
				break
			}
		}
		if found {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !found {
		t.Fatalf("ListTeams result never exposed output_description; messages=%s", e.Mock.summary())
	}
}

// TestPendingFailureDowngradedWhenRetryDispatches: the first dispatch fails
// (worker never called a tool), the woken caller retries with a new dispatch,
// and that wake-up turn must not end as failed because it started new work.
func TestPendingFailureDowngradedWhenRetryDispatches(t *testing.T) {
	judge(t, "I-RECORDS-3", "records")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RECORDS-3", fixture: "records"})
	e.Mock.script(
		step{
			match: []string{"You are the desk"},
			toolCalls: []mockToolCall{{
				ID:   "call_team_1",
				Name: "Team",
				Args: map[string]any{
					"subagent_type": "worker",
					"prompt":        "do the work",
					"description":   "first try",
				},
			}},
		},
		step{match: []string{"You are the desk"}, text: "dispatched"},
		step{match: []string{"You are the worker"}, text: "did nothing"},
		step{
			match: []string{"You are the desk"},
			toolCalls: []mockToolCall{{
				ID:   "call_team_2",
				Name: "Team",
				Args: map[string]any{
					"subagent_type": "worker",
					"prompt":        "do the work again",
					"description":   "retry",
				},
			}},
		},
		step{match: []string{"You are the desk"}, text: "retrying", repeat: true},
		step{match: []string{"You are the worker"}, toolCalls: []mockToolCall{{
			ID: "call_read_1", Name: "Read", Args: map[string]any{"file": ".agents/flows/default.yml"},
		}}},
		step{match: []string{"You are the worker"}, text: "worker done", repeat: true},
	)

	first := e.runTurn(map[string]any{"input": "start the work"})

	deadline := time.Now().Add(25 * time.Second)
	completedRetry := false
	for time.Now().Before(deadline) {
		failedTasks, completedTasks := 0, 0
		for _, record := range taskRecords(t, e.Root) {
			if fieldString(record, "tool_name") != "TeamRun" {
				continue
			}
			result, _ := record["result"].(map[string]any)
			if success, _ := result["success"].(bool); success {
				completedTasks++
			} else {
				failedTasks++
			}
		}
		if failedTasks >= 1 && completedTasks >= 1 {
			completedRetry = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !completedRetry {
		t.Fatalf("expected a failed first TeamRun and a completed retry; tasks=%v", taskRecords(t, e.Root))
	}

	events := readSession(t, e.Root, first.Session.ID)
	for _, ev := range events {
		if ev.Type != "session.turn.ended" {
			continue
		}
		payload, _ := ev.Raw["payload"].(map[string]any)
		if stopReason, _ := payload["stop_reason"].(string); stopReason == "failed" {
			t.Fatalf("a wake-up turn that retried was marked failed: %v", payload)
		}
	}
	foundFailureText := false
	for _, request := range e.Mock.requests() {
		if strings.Contains(requestText(request), "without calling any tool") {
			foundFailureText = true
			break
		}
	}
	if !foundFailureText {
		t.Fatalf("caller never saw the failed dispatch reason; messages=%s", e.Mock.summary())
	}
}
