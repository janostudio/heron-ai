package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// eventMockRuntime is a mockRuntime that also accepts external events, so the
// HTTP ingress tests can assert what an event request reached the runtime with.
type eventMockRuntime struct {
	mockRuntime
	events       []types.UserInput
	async        []bool
	createCalls  int
	consumedKeys map[string]bool
	noMatchKeys  map[string]bool
	wouldFire    []*types.TriggerInfo
}

func (m *eventMockRuntime) CreateSession(_ context.Context, _ string) (types.FlowSession, error) {
	m.createCalls++
	return types.FlowSession{ID: "fs_new"}, nil
}

// EventConsumed answers from a fixed key set so a test can exercise the
// session-free duplicate short-circuit.
func (m *eventMockRuntime) EventConsumed(_ context.Context, source, eventID string) (bool, error) {
	return m.consumedKeys[source+"\x00"+eventID], nil
}

// EventWouldFire reports whether the event matches a subscription. Keys in
// noMatchKeys are delivered but unmatched; every other delivery matches, so the
// existing fixtures keep their old flow.
func (m *eventMockRuntime) EventWouldFire(_ context.Context, trigger *types.TriggerInfo) (bool, error) {
	m.wouldFire = append(m.wouldFire, trigger)
	if trigger == nil {
		return false, nil
	}
	return !m.noMatchKeys[trigger.Source+"\x00"+trigger.EventID], nil
}

func (m *eventMockRuntime) EnqueueEvent(_ context.Context, _ string, in types.UserInput, async bool) (types.FlowTurnResult, error) {
	m.events = append(m.events, in)
	m.async = append(m.async, async)
	return m.result, m.err
}

// AC-10: an unknown origin and an event without an idempotency key are both 400
// and reach no runtime at all.
func TestEventIngressRejectsBadOriginOrMissingTrigger(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown origin", body: `{"origin":"webhook","input":"hi"}`},
		{name: "event without trigger", body: `{"origin":"event","input":"hi"}`},
		{name: "event without source", body: `{"origin":"event","input":"hi","trigger":{"event_id":"e1"}}`},
		{name: "event without event_id", body: `{"origin":"event","input":"hi","trigger":{"source":"gh"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := &eventMockRuntime{}
			h := NewRuntimeHandler(rt)
			rr := httptest.NewRecorder()
			req := sessionRequest(http.MethodPost, "fs_x", "turns", tt.body)
			h.HandleTurns(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
			}
			if len(rt.events) != 0 {
				t.Fatalf("a rejected request must not reach the runtime: %#v", rt.events)
			}
		})
	}
}

// AC-1: a duplicate delivery answers 202 with duplicate=true and does not claim
// the message was queued.
func TestEventIngressReturnsDuplicate(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{
		Session:   types.FlowSession{ID: "fs_x"},
		Duplicate: true,
	}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := sessionRequest(http.MethodPost, "fs_x", "turns",
		`{"origin":"event","trigger":{"source":"gh","event_id":"evt-1"},"input":"hi"}`)
	h.HandleTurns(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body=%s)", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["duplicate"] != true {
		t.Fatalf("duplicate = %v, want true", body["duplicate"])
	}
	if body["queued"] != false {
		t.Fatalf("queued = %v, want false", body["queued"])
	}
	if len(rt.events) != 1 || rt.events[0].Trigger == nil || rt.events[0].Trigger.EventID != "evt-1" {
		t.Fatalf("the runtime must receive the event: %#v", rt.events)
	}
	if !rt.async[0] {
		t.Fatalf("POST /turns accepts asynchronously, async=%v", rt.async[0])
	}
}

// An event on the synchronous path (?wait=1) goes through EnqueueEvent too, so
// the event is never started as a plain user turn.
func TestEventIngressWaitPathUsesEventRuntime(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{Session: types.FlowSession{ID: "fs_x"}, Turn: types.FlowTurn{ID: "ft_1"}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := sessionRequest(http.MethodPost, "fs_x", "turns?wait=1",
		`{"origin":"event","trigger":{"source":"gh","event_id":"evt-2"},"input":"hi"}`)
	h.HandleTurns(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if len(rt.events) != 1 {
		t.Fatalf("events = %d, want 1", len(rt.events))
	}
	if rt.async[0] {
		t.Fatalf("wait=1 runs synchronously, async=%v", rt.async[0])
	}
	if rt.handleCalls != 0 {
		t.Fatalf("an event must not be routed to the user-input path (handleCalls=%d)", rt.handleCalls)
	}
}

// A user message without an origin keeps the documented behaviour: it goes to the
// targeted/user path, not the event path.
func TestUserIngressStillUsesUserPath(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{Session: types.FlowSession{ID: "fs_x"}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := sessionRequest(http.MethodPost, "fs_x", "turns?wait=1", `{"input":"hello"}`)
	h.HandleTurns(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if len(rt.events) != 0 {
		t.Fatalf("a plain message must not go through EnqueueEvent")
	}
	if rt.handleCalls != 1 {
		t.Fatalf("handleCalls = %d, want 1", rt.handleCalls)
	}
}

// HandleRun with an event origin creates the session and then delivers the event:
// Start has no way to carry an origin.
func TestEventIngressOnNewSession(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{Session: types.FlowSession{ID: "fs_new"}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions",
		strings.NewReader(`{"origin":"event","trigger":{"source":"gh","event_id":"evt-3"},"input":"hi"}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if len(rt.events) != 1 {
		t.Fatalf("events = %d, want 1", len(rt.events))
	}
}

// Numbers in the request body must reach the runtime as the literal the caller
// sent: decoding to float64 would print 1234567890 as 1.23456789e+09 in a
// filter comparison or a dispatch value.
func TestEventIngressKeepsNumbersAsWritten(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{Session: types.FlowSession{ID: "fs_x"}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := sessionRequest(http.MethodPost, "fs_x", "turns?wait=1",
		`{"origin":"event","trigger":{"source":"gh","event_id":"evt-num",`+
			`"payload":{"number":1000000,"id":1234567890}},"input":"hi"}`)
	h.HandleTurns(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if len(rt.events) != 1 || rt.events[0].Trigger == nil {
		t.Fatalf("events = %#v", rt.events)
	}
	payload := rt.events[0].Trigger.Payload
	if got := fmt.Sprint(payload["number"]); got != "1000000" {
		t.Fatalf("payload.number = %v (%s), want 1000000", payload["number"], got)
	}
	if got := fmt.Sprint(payload["id"]); got != "1234567890" {
		t.Fatalf("payload.id = %v (%s), want 1234567890 without an exponent", payload["id"], got)
	}
}

// An event whose request names its own target Team is refused: the destination
// comes from the flow's event subscription, so the field would silently do
// nothing.
func TestEventIngressRejectsTargetFields(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{name: "team", body: `{"origin":"event","trigger":{"source":"gh","event_id":"e"},"team":"other","input":"hi"}`},
		{name: "task_key", body: `{"origin":"event","trigger":{"source":"gh","event_id":"e"},"task_key":"k","input":"hi"}`},
		{name: "new_instance", body: `{"origin":"event","trigger":{"source":"gh","event_id":"e"},"new_instance":true,"input":"hi"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt := &eventMockRuntime{}
			h := NewRuntimeHandler(rt)
			rr := httptest.NewRecorder()
			req := sessionRequest(http.MethodPost, "fs_x", "turns", tt.body)
			h.HandleTurns(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
			}
			if len(rt.events) != 0 {
				t.Fatalf("a rejected request must not reach the runtime")
			}
		})
	}
}

// A bad origin is reported even when the body carries no input: the empty-input
// shortcut for "open a new session" must not swallow the 400.
func TestHandleRunRejectsBadOriginBeforeOpeningSession(t *testing.T) {
	rt := &eventMockRuntime{}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(`{"origin":"webhook"}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "unknown origin") {
		t.Fatalf("body = %q, want the unknown-origin reason", rr.Body.String())
	}
	if rt.createCalls != 0 {
		t.Fatalf("createCalls = %d, want 0 (no session may be opened)", rt.createCalls)
	}
}

// A redelivery of a consumed event with no session must answer duplicate without
// opening an empty session.
func TestEventIngressDuplicateWithoutSessionDoesNotCreate(t *testing.T) {
	rt := &eventMockRuntime{
		consumedKeys: map[string]bool{"gh\x00evt-dup": true},
	}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions",
		strings.NewReader(`{"origin":"event","trigger":{"source":"gh","event_id":"evt-dup"},"input":"hi"}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["duplicate"] != true {
		t.Fatalf("duplicate = %v, want true", body["duplicate"])
	}
	if rt.createCalls != 0 {
		t.Fatalf("createCalls = %d, want 0 (a duplicate must not open a session)", rt.createCalls)
	}
	if len(rt.events) != 0 {
		t.Fatalf("the duplicate must not reach EnqueueEvent")
	}
}

// An unmatched event with no session opens nothing: no empty session, no
// EnqueueEvent, an empty FlowTurnResult. This holds without an input too —
// an external event may omit it (the runtime builds a fallback text).
func TestEventIngressUnmatchedWithoutSessionDoesNotCreate(t *testing.T) {
	rt := &eventMockRuntime{noMatchKeys: map[string]bool{"ci\x00evt-unmatched": true}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions",
		strings.NewReader(`{"origin":"event","trigger":{"source":"ci","event_id":"evt-unmatched"}}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["duplicate"] == true {
		t.Fatalf("an unmatched delivery is not a duplicate: %v", body)
	}
	if session, _ := body["session"].(map[string]any); session != nil {
		if id, _ := session["id"].(string); id != "" {
			t.Fatalf("session.id = %q, want empty", id)
		}
	}
	if rt.createCalls != 0 {
		t.Fatalf("createCalls = %d, want 0 (an unmatched event must not open a session)", rt.createCalls)
	}
	if len(rt.events) != 0 {
		t.Fatalf("the unmatched event must not reach EnqueueEvent")
	}
	if len(rt.wouldFire) != 1 {
		t.Fatalf("EventWouldFire calls = %d, want 1", len(rt.wouldFire))
	}
}

// An unmatched event that DOES carry an input takes the same path: the
// empty-input shortcut for "open a new session" must not swallow it.
func TestEventIngressUnmatchedWithInputDoesNotCreate(t *testing.T) {
	rt := &eventMockRuntime{noMatchKeys: map[string]bool{"ci\x00evt-unmatched-in": true}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions",
		strings.NewReader(`{"origin":"event","trigger":{"source":"ci","event_id":"evt-unmatched-in"},"input":"hi"}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if rt.createCalls != 0 {
		t.Fatalf("createCalls = %d, want 0", rt.createCalls)
	}
	if len(rt.events) != 0 {
		t.Fatalf("the unmatched event must not reach EnqueueEvent")
	}
}

// An event without input that DOES match still runs: the session is created and
// the delivery reaches EnqueueEvent with an empty text (the runtime builds the
// event text).
func TestEventIngressMatchedWithoutInputCreatesSession(t *testing.T) {
	rt := &eventMockRuntime{}
	rt.result = types.FlowTurnResult{Session: types.FlowSession{ID: "fs_new"}}
	h := NewRuntimeHandler(rt)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions",
		strings.NewReader(`{"origin":"event","trigger":{"source":"gh","event_id":"evt-no-input"}}`))
	h.HandleRun(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if rt.createCalls != 1 {
		t.Fatalf("createCalls = %d, want 1", rt.createCalls)
	}
	if len(rt.events) != 1 {
		t.Fatalf("events = %d, want 1", len(rt.events))
	}
}
