package view

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// targetedHandlerRuntime answers both the plain and the targeted entry points so
// a test can tell which one the handler chose.
type targetedHandlerRuntime struct {
	handlerFlowRuntime
	received *types.UserInput
	submits  int
}

func (r *targetedHandlerRuntime) HandleUserInput(_ context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	r.received = &in
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID}}, nil
}

func (r *targetedHandlerRuntime) SubmitInput(_ context.Context, sessionID, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	r.submits++
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID}, Queued: true}, nil
}

func (r *targetedHandlerRuntime) SubmitUserInput(_ context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	r.received = &in
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID}, Queued: true}, nil
}

// The team field has to reach the runtime untouched: parsing it here would give
// the three input paths three different ideas of what it means.
func TestTurnPassesTeamToRuntime(t *testing.T) {
	runtime := &targetedHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-1/turns?wait=1",
		strings.NewReader(`{"input":"look at it","team":"review"}`))
	request.SetPathValue("id", "fs-1")
	recorder := httptest.NewRecorder()

	handler.HandleTurns(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.NotNil(t, runtime.received)
	require.Equal(t, "review", runtime.received.Team)
	require.Equal(t, "look at it", runtime.received.Text)
}

// A runtime that cannot start a turn at a named Team must say so instead of
// quietly answering from the entry Team.
func TestTurnRejectsTeamWhenRuntimeCannotTarget(t *testing.T) {
	runtime := &untargetedHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-1/turns?wait=1",
		strings.NewReader(`{"input":"look at it","team":"review"}`))
	request.SetPathValue("id", "fs-1")
	recorder := httptest.NewRecorder()

	handler.HandleTurns(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), "does not support")
	require.False(t, runtime.handled, "the message must not be sent to the entry Team instead")
}

// Asynchronous submission carries the target too, otherwise a message sent while
// a turn is running would lose it in the queue.
func TestSubmitInputPassesTeamToRuntime(t *testing.T) {
	runtime := &targetedHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-1/turns",
		strings.NewReader(`{"input":"look at it","team":"review"}`))
	request.SetPathValue("id", "fs-1")
	recorder := httptest.NewRecorder()

	handler.HandleTurns(recorder, request)

	require.Equal(t, http.StatusAccepted, recorder.Code)
	require.NotNil(t, runtime.received)
	require.Equal(t, "review", runtime.received.Team)
	require.Zero(t, runtime.submits, "the plain submit path must not be used when a Team is named")
}

// untargetedHandlerRuntime implements only the original interfaces.
type untargetedHandlerRuntime struct {
	handlerFlowRuntime
}

func (r *untargetedHandlerRuntime) HandleInputWithContext(_ context.Context, sessionID, input string, _ []types.ContextBlock) (types.FlowTurnResult, error) {
	r.handled = true
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID}}, nil
}
