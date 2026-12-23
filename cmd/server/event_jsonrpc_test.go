package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// eventJSONRPCStub is a jsonRPCFlowRuntimeStub that also accepts external
// events, recording what the event path was handed.
type eventJSONRPCStub struct {
	jsonRPCFlowRuntimeStub
	events       []types.UserInput
	async        []bool
	createCalls  int
	consumedKeys map[string]bool
	noMatchKeys  map[string]bool
}

func (s *eventJSONRPCStub) CreateSession(_ context.Context, _ string) (types.FlowSession, error) {
	s.createCalls++
	return types.FlowSession{ID: "fs-new"}, nil
}

// EventConsumed answers from a fixed key set so a test can exercise the
// session-free duplicate short-circuit.
func (s *eventJSONRPCStub) EventConsumed(_ context.Context, source, eventID string) (bool, error) {
	return s.consumedKeys[source+"\x00"+eventID], nil
}

// EventWouldFire reports whether the event matches a subscription. Keys in
// noMatchKeys are unmatched; every other delivery matches, so the existing
// fixtures keep their old flow.
func (s *eventJSONRPCStub) EventWouldFire(_ context.Context, trigger *types.TriggerInfo) (bool, error) {
	if trigger == nil {
		return false, nil
	}
	return !s.noMatchKeys[trigger.Source+"\x00"+trigger.EventID], nil
}

func (s *eventJSONRPCStub) EnqueueEvent(_ context.Context, _ string, in types.UserInput, async bool) (types.FlowTurnResult, error) {
	s.events = append(s.events, in)
	s.async = append(s.async, async)
	return types.FlowTurnResult{Session: types.FlowSession{ID: "fs-1", Status: types.SessionIdle}, Duplicate: s.events[0].Trigger.EventID == "evt-dup"}, nil
}

// decodeLastResponse parses the last JSON line the server wrote.
func decodeLastResponse(t *testing.T, output *bytes.Buffer) jsonRPCResponse {
	t.Helper()
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	require.NotEmpty(t, lines)
	var response jsonRPCResponse
	require.NoError(t, json.Unmarshal(lines[len(lines)-1], &response))
	return response
}

// AC-10: JSON-RPC turn rejects an unknown origin and a missing trigger identity
// with -32602 before reaching the runtime.
func TestJSONRPCTurnRejectsBadOriginAndTrigger(t *testing.T) {
	for _, tt := range []struct {
		name   string
		params string
	}{
		{name: "unknown origin", params: `{"input":"hi","origin":"webhook"}`},
		{name: "event without trigger", params: `{"input":"hi","origin":"event"}`},
		{name: "event without event_id", params: `{"input":"hi","origin":"event","trigger":{"source":"gh"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stub := &eventJSONRPCStub{}
			var output bytes.Buffer
			server := newJSONRPCServer(stub, "test-flow", &output)
			require.NoError(t, server.Serve(context.Background(), strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"turn","params":`+tt.params+`}`+"\n")))
			response := decodeLastResponse(t, &output)
			require.NotNil(t, response.Error)
			require.Equal(t, jsonRPCInvalidParams, response.Error.Code)
			require.Empty(t, stub.events, "a rejected request must not reach the runtime")
		})
	}
}

// AC-1/AC-2: a valid event goes to the event runtime (never Resume or Start), and
// the reply carries duplicate.
func TestJSONRPCTurnDeliversEvent(t *testing.T) {
	stub := &eventJSONRPCStub{}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"session_id":"fs-1","input":"hi","origin":"event","trigger":{"source":"gh","event_id":"evt-dup","type":"pull_request.review_comment.created"}}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.Nil(t, response.Error, "a valid event must be accepted")
	require.Len(t, stub.events, 1)
	require.Equal(t, "event", stub.events[0].Origin)
	require.Equal(t, "evt-dup", stub.events[0].Trigger.EventID)
	require.False(t, stub.async[0], "JSON-RPC runs the turn in the request")
	require.Zero(t, stub.resumeCalls, "an event must never be routed to Resume")
	require.Zero(t, stub.startCalls, "an event must never be routed to Start")

	var result jsonRPCTurnResult
	raw, err := json.Marshal(response.Result)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &result))
	require.True(t, result.Duplicate)
}

// An event without a session opens one first, mirroring a targeted turn.
func TestJSONRPCEventCreatesSessionWhenMissing(t *testing.T) {
	stub := &eventJSONRPCStub{}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"input":"hi","origin":"event","trigger":{"source":"gh","event_id":"evt-1"}}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.Len(t, stub.events, 1)
	require.Nil(t, response.Error)
}

// A plain turn still goes through the old path: no origin means no event.
func TestJSONRPCTurnWithoutOriginStaysUserTurn(t *testing.T) {
	stub := &eventJSONRPCStub{}
	stub.status = types.FlowSession{ID: "fs-1", Status: types.SessionIdle}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"session_id":"fs-1","input":"hello"}}`+"\n")))

	require.Empty(t, stub.events)
	require.Equal(t, 1, stub.resumeCalls, "an idle plain turn still resumes")
}

// Numbers in the request body must reach the runtime as the literal the caller
// sent: decoding to float64 would print 1234567890 as 1.23456789e+09 in a
// filter comparison or a dispatch value.
func TestJSONRPCEventKeepsNumbersAsWritten(t *testing.T) {
	stub := &eventJSONRPCStub{}
	stub.status = types.FlowSession{ID: "fs-1", Status: types.SessionIdle}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"session_id":"fs-1","input":"hi","origin":"event",`+
			`"trigger":{"source":"gh","event_id":"evt-num","payload":{"number":1000000,"id":1234567890}}}}`+"\n")))

	require.Len(t, stub.events, 1)
	require.NotNil(t, stub.events[0].Trigger)
	payload := stub.events[0].Trigger.Payload
	require.Equal(t, "1000000", fmt.Sprint(payload["number"]))
	require.Equal(t, "1234567890", fmt.Sprint(payload["id"]), "no exponent")
}

// A ticket that names its own target Team is refused: the destination comes from
// the flow's event subscription.
func TestJSONRPCEventRejectsTargetFields(t *testing.T) {
	stub := &eventJSONRPCStub{}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"session_id":"fs-1","input":"hi","origin":"event",`+
			`"trigger":{"source":"gh","event_id":"evt-1"},"team":"other"}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.NotNil(t, response.Error)
	require.Equal(t, jsonRPCInvalidParams, response.Error.Code)
	require.Empty(t, stub.events)
}

// A redelivery of a consumed event with no session must answer duplicate without
// opening an empty session.
func TestJSONRPCEventDuplicateWithoutSessionDoesNotCreate(t *testing.T) {
	stub := &eventJSONRPCStub{consumedKeys: map[string]bool{"gh\x00evt-dup": true}}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"input":"hi","origin":"event",`+
			`"trigger":{"source":"gh","event_id":"evt-dup"}}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.Nil(t, response.Error)
	var result jsonRPCTurnResult
	raw, err := json.Marshal(response.Result)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &result))
	require.True(t, result.Duplicate)
	require.Zero(t, stub.createCalls, "a duplicate must not open a session")
	require.Empty(t, stub.events, "the duplicate must not reach EnqueueEvent")
}

// An unmatched event with no session opens nothing, and no input is required
// for an external event: the delivery reaches the match check instead of being
// rejected as "input is required".
func TestJSONRPCEventUnmatchedWithoutSessionDoesNotCreate(t *testing.T) {
	stub := &eventJSONRPCStub{noMatchKeys: map[string]bool{"ci\x00evt-unmatched": true}}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"origin":"event","trigger":{"source":"ci","event_id":"evt-unmatched"}}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.Nil(t, response.Error, "an unmatched event is not an error")
	var result jsonRPCTurnResult
	raw, err := json.Marshal(response.Result)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &result))
	require.Empty(t, result.SessionID)
	require.False(t, result.Duplicate)
	require.Zero(t, stub.createCalls, "an unmatched event must not open a session")
	require.Empty(t, stub.events, "the unmatched event must not reach EnqueueEvent")
}

// An event without input that matches still runs: a session is created and the
// delivery reaches EnqueueEvent.
func TestJSONRPCEventMatchedWithoutInputRuns(t *testing.T) {
	stub := &eventJSONRPCStub{}
	var output bytes.Buffer
	server := newJSONRPCServer(stub, "test-flow", &output)
	require.NoError(t, server.Serve(context.Background(), strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"turn","params":{"origin":"event","trigger":{"source":"gh","event_id":"evt-no-input"}}}`+"\n")))

	response := decodeLastResponse(t, &output)
	require.Nil(t, response.Error)
	require.Equal(t, 1, stub.createCalls)
	require.Len(t, stub.events, 1)
	require.Equal(t, "evt-no-input", stub.events[0].Trigger.EventID)
}
