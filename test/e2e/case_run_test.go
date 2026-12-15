//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// TestRun1SingleTurnProducesTerminalResult covers I-RUN-1: one request produces
// one turn that reaches a state a client can act on, and the reply is the
// model's answer — not a status blob, not empty.
func TestRun1SingleTurnProducesTerminalResult(t *testing.T) {
	judge(t, "I-RUN-1", "loop")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RUN-1"})
	e.Mock.script(textStep("e2e-answer-1"))

	started := time.Now()
	body, status, err := e.do(http.MethodPost, "/api/sessions", map[string]any{"input": "第一个问题"})
	if err != nil {
		t.Fatalf("POST /api/run: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s", status, strings.TrimSpace(string(body)))
	}

	var result turnResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode: %v body=%s", err, strings.TrimSpace(string(body)))
	}
	if result.Session.ID == "" {
		t.Fatalf("no session id in response: %s", strings.TrimSpace(string(body)))
	}
	writeTrace(t, e, httpTrace{
		Method: http.MethodPost, Path: "/api/sessions", Status: status,
		DurationMS: time.Since(started).Milliseconds(), BodyLen: len(body),
	}, result.Session.ID, nil)

	reply := strings.TrimSpace(result.FinalReply)
	if reply == "" {
		reply = strings.TrimSpace(result.Reply)
	}
	if reply == "" {
		t.Fatalf("empty reply; result=%s", strings.TrimSpace(string(body)))
	}
	if reply != "e2e-answer-1" {
		t.Fatalf("reply=%q; want the model's answer %q", reply, "e2e-answer-1")
	}

	events := waitForEvent(t, e.Root, result.Session.ID, 10*time.Second, turnTerminated)
	if !hasEvent(events, "session.agent.model_response") {
		t.Fatalf("no session.agent.model_response event; types=%v", typesOf(events))
	}
	if reason, _ := finalTurnEndpoint(events); reason == "" {
		t.Fatalf("turn never reported how it ended; types=%v", typesOf(events))
	}
}

// TestRun2EmptyBodyOpensASessionWithoutExecuting covers I-RUN-2 with the shape a
// person's "new session" takes: no content, no turn, just a conversation to type
// into.
//
// What this pins is the boundary between three requests that look similar:
// `{}` opens an empty session and runs nothing, `{"input":"   "}` is a caller
// that meant to send something and gets 400, and malformed JSON creates nothing.
func TestRun2EmptyBodyOpensASessionWithoutExecuting(t *testing.T) {
	judge(t, "I-RUN-2", "http")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RUN-2"})
	before := sessionDirs(t, e.Root)

	body, status, err := e.do(http.MethodPost, "/api/sessions", nil)
	if err != nil {
		t.Fatalf("POST /api/run: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("empty body: status=%d body=%s; want 200 with an empty session", status, strings.TrimSpace(string(body)))
	}
	var created turnResult
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode created session: %v body=%s", err, strings.TrimSpace(string(body)))
	}
	if created.Session.ID == "" {
		t.Fatalf("empty body returned no session id: %s", strings.TrimSpace(string(body)))
	}
	if created.Session.Status != string(types.SessionCreated) {
		t.Fatalf("new session status = %q, want %q: opening a conversation must not start a turn",
			created.Session.Status, types.SessionCreated)
	}

	// Whitespace is a caller mistake, not a request for an empty session.
	body, status, err = e.do(http.MethodPost, "/api/sessions", map[string]any{"input": "   "})
	if err != nil {
		t.Fatalf("POST whitespace input: %v", err)
	}
	if status != http.StatusBadRequest {
		t.Fatalf("whitespace input: status=%d body=%s; want 400", status, strings.TrimSpace(string(body)))
	}

	malformed := []byte(`{"input": `)
	body, status, err = e.doRaw(http.MethodPost, "/api/sessions", "application/json", malformed)
	if err != nil {
		t.Fatalf("POST malformed: %v", err)
	}
	if status != http.StatusBadRequest {
		t.Fatalf("malformed body: status=%d body=%s; want 400", status, strings.TrimSpace(string(body)))
	}

	// Exactly one session exists: the empty one. The rejected requests created
	// nothing, and nothing reached the model.
	if after := sessionDirs(t, e.Root); len(after) != len(before)+1 {
		t.Fatalf("sessions before=%v after=%v; want exactly one new (empty) session", before, after)
	}
	if calls := e.Mock.callCount(); calls != 0 {
		t.Fatalf("requests reached the model %d times; want 0", calls)
	}
}

// TestRun3SecondTurnSeesFirstInput covers I-RUN-3 at the level the fixture
// actually promises. The flow declares `inputs.user_message: true`, so a
// continuation must carry the earlier user input; whether the earlier *answer*
// is also visible depends on the flow declaring records as inputs, which this
// fixture does not — that promise is I-CTX-1 and needs a dispatch fixture.
//
// Scoping the assertion to the configured inputs is not a relaxation: asserting
// answer carry-over here would fail for a configuration reason and teach the
// wrong lesson.
func TestRun3SecondTurnSeesFirstInput(t *testing.T) {
	judge(t, "I-RUN-3", "loop")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RUN-3"})
	e.Mock.script(textStep("第一轮答案"), textStep("第二轮答案"))

	first := e.runTurn(map[string]any{"input": "第一轮问题"})
	second := e.runTurn(map[string]any{"flow_session_id": first.Session.ID, "input": "第二轮问题"})

	if second.Session.ID != first.Session.ID {
		t.Fatalf("continuation created a new session: first=%s second=%s", first.Session.ID, second.Session.ID)
	}

	requests := e.Mock.requests()
	if len(requests) < 2 {
		t.Fatalf("model called %d times; want 2", len(requests))
	}
	secondRequest := requests[len(requests)-1]
	var history strings.Builder
	for _, message := range secondRequest.Messages {
		history.WriteString(message.textOf())
		history.WriteString("\n")
	}
	text := history.String()
	if !strings.Contains(text, "第一轮问题") {
		t.Fatalf("second request lost the first turn's input; messages=%s", e.Mock.summary())
	}
	if strings.TrimSpace(second.FinalReply) == "" && strings.TrimSpace(second.Reply) == "" {
		t.Fatalf("second turn produced no reply")
	}

	writeTrace(t, e, httpTrace{Method: http.MethodPost, Path: "/api/sessions", Status: http.StatusOK},
		second.Session.ID, map[string]any{
			"model_calls":     len(requests),
			"answers_visible": strings.Contains(text, "第一轮答案"),
			"note":            "answer carry-over is I-CTX-1, judged with a record-declaring fixture",
		})
}

// TestRun4GetReadsIndexWithoutExecuting covers I-RUN-4: GET is a read. The same
// path serves the session index and the turn API, so the method is what decides
// meaning — and a read must not start an agent turn.
func TestRun4GetReadsIndexWithoutExecuting(t *testing.T) {
	judge(t, "I-RUN-4", "http")

	e := newEnv(t, envOptions{caseName: t.Name(), intent: "I-RUN-4"})
	before := sessionDirs(t, e.Root)

	body, status, err := e.do(http.MethodGet, "/api/sessions", nil)
	if err != nil {
		t.Fatalf("GET /api/sessions: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("GET /api/sessions: status=%d body=%s; want 200", status, strings.TrimSpace(string(body)))
	}
	if !json.Valid(body) {
		t.Fatalf("GET /api/sessions returned non-JSON: %s", strings.TrimSpace(string(body)))
	}
	if after := sessionDirs(t, e.Root); len(after) != len(before) {
		t.Fatalf("GET created sessions: before=%v after=%v", before, after)
	}
	if calls := e.Mock.callCount(); calls != 0 {
		t.Fatalf("GET reached the model %d times; want 0", calls)
	}
}
