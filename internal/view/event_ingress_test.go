package view

import (
	"context"
	"encoding/json"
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
	events []types.UserInput
	async  []bool
}

func (m *eventMockRuntime) CreateSession(_ context.Context, _ string) (types.FlowSession, error) {
	return types.FlowSession{ID: "fs_new"}, nil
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
