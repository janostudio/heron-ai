package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// eventJSONRPCStub is a jsonRPCFlowRuntimeStub that also accepts external
// events, recording what the event path was handed.
type eventJSONRPCStub struct {
	jsonRPCFlowRuntimeStub
	events []types.UserInput
	async  []bool
}

func (s *eventJSONRPCStub) CreateSession(_ context.Context, _ string) (types.FlowSession, error) {
	return types.FlowSession{ID: "fs-new"}, nil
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
