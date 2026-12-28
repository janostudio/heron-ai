package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// headRuntime answers the optional capabilities the head endpoint folds in:
// topology, recovery state and the batch recovery flags the row carries.
type headRuntime struct {
	mockRuntime
	topology       types.FlowTopology
	topologyErr    error
	recoveryStatus types.RecoveryStatus
	recoveryErr    error
}

func (r *headRuntime) Topology(context.Context, string) (types.FlowTopology, error) {
	return r.topology, r.topologyErr
}

func (r *headRuntime) RecoveryStatus(context.Context, string) (types.RecoveryStatus, error) {
	return r.recoveryStatus, r.recoveryErr
}

func (r *headRuntime) Recover(context.Context, string, types.RecoveryRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}

func (r *headRuntime) RecoveryFlags(_ context.Context, ids []string) map[string]types.RecoveryFlag {
	out := make(map[string]types.RecoveryFlag, len(ids))
	for _, id := range ids {
		out[id] = types.RecoveryFlag{
			Running:     r.recoveryStatus.Running,
			Interrupted: len(r.recoveryStatus.Interrupted) > 0,
			Count:       len(r.recoveryStatus.Interrupted),
		}
	}
	return out
}

func (r *headRuntime) BusySessions(context.Context, []string) map[string]bool {
	return map[string]bool{}
}

func newHeadFixture(t *testing.T, rt *headRuntime) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_head_fixture"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	appendEvent := func(eventType, turnID string, payload map[string]any) {
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID, CreatedAt: at},
			Payload:     payload,
		})
		require.NoError(t, err)
	}
	appendEvent(types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle, Title: "首屏标题"},
	})
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "第一问"}
	appendEvent(types.EventFlowTurnStarted, "ft_1", map[string]any{"input": turn.Input, "turn": turn})
	appendEvent(types.EventAgentModelResponse, "ft_1", map[string]any{"model": "gpt-4o", "text": "回答", "round": 0})
	// A completed agent call whose checkpoint carries a large messages list: the
	// summary projection must leave it out of the first screen.
	appendEvent(types.EventAgentTurnCompleted, "ft_1", map[string]any{
		"call_result": map[string]any{
			"status": "completed",
			"reply":  "done",
			"checkpoint": map[string]any{
				"id":            "ck_1",
				"status":        "waiting_input",
				"messages":      []any{map[string]any{"role": "user", "text": strings.Repeat("过程", 200)}},
				"pending_input": map[string]any{"question": "q"},
			},
			"records":       []any{map[string]any{"name": "r"}},
			"workspace_ops": []any{map[string]any{"path": "a.go"}},
			"requests":      []any{map[string]any{"round": 0}},
		},
	})
	appendEvent(types.EventFlowTurnEnded, "ft_1", map[string]any{"turn": turn, "origin": "user", "reply": "回答一"})

	handler := NewRuntimeHandlerWithSessionsAndTasks(rt, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}

// The head answer covers the four requests the first screen used to make: the
// record page, the task summary, the topology snapshot and the recovery state.
func TestSessionHeadCoversFirstScreenAnswers(t *testing.T) {
	rt := &headRuntime{
		topology: types.FlowTopology{FlowID: "demo", Entry: "desk"},
		recoveryStatus: types.RecoveryStatus{Interrupted: []types.InterruptedExecution{{
			Kind: "team_turn", TeamTurnID: "tt_1",
		}}},
	}
	handler, sessionID := newHeadFixture(t, rt)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var payload map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	// Record page fields: session, facts, turns, events, pending, call_agents.
	require.Contains(t, payload, "session")
	require.Contains(t, payload, "facts")
	require.Contains(t, payload, "events")
	require.Contains(t, payload, "turns")
	require.Contains(t, payload, "pending_input")
	require.Contains(t, payload, "pending_approval")
	require.Contains(t, payload, "turn_parents")
	require.Contains(t, payload, "call_agents")
	// The task rail's summary is the /tasks?view=sidebar shape.
	tasks, ok := payload["tasks"].(map[string]any)
	require.True(t, ok, "the head must carry the task rail summary")
	require.Contains(t, tasks, "summary")
	require.Contains(t, tasks, "tasks")
	require.Equal(t, sessionID, tasks["session_id"])
	// The topology snapshot travels too.
	topology, ok := payload["topology"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "demo", topology["flow_id"])
	// The recovery state: what the page read from /recovery for the open session.
	require.Equal(t, false, payload["running"])
	interrupted, ok := payload["interrupted"].([]any)
	require.True(t, ok)
	require.Len(t, interrupted, 1)
	// The row the sidebar would show, with the same flags.
	row, ok := payload["row"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, row["interrupted"])
	require.Equal(t, float64(1), row["recovery_count"])
}

// The first screen is the summary layer: no checkpoint.messages or blob bodies
// reach it, and the fields left out are marked as omitted, not truncated.
func TestSessionHeadSendsSummaryProjectionOnly(t *testing.T) {
	rt := &headRuntime{topology: types.FlowTopology{FlowID: "demo"}}
	handler, sessionID := newHeadFixture(t, rt)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	body := recorder.Body.String()
	require.NotContains(t, body, strings.Repeat("过程", 20), "the checkpoint messages must not be inlined")
	require.Contains(t, body, "omitted")
	require.NotContains(t, body, "\"truncated\"", "the first screen reports omitted, not truncated")

	// fields=blob is the on-demand read, not the opening page.
	for _, query := range []string{"?fields=blob", "?fields=full", "?with_blob=1"} {
		bad := httptest.NewRecorder()
		badReq := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head"+query, nil)
		badReq.SetPathValue("id", sessionID)
		handler.HandleSessionHead(bad, badReq)
		require.Equal(t, http.StatusBadRequest, bad.Code, query)
	}
}

// A runtime that cannot answer topology still answers the first screen: the
// topology field goes out as null and the board keeps its event-derived view.
func TestSessionHeadDegradesWithoutTopology(t *testing.T) {
	t.Run("runtime without TopologyRuntime", func(t *testing.T) {
		handler, sessionID := newHeadFixture(t, &headRuntime{})
		handler.runtime = &recoveryFlagRuntimeNoTopology{}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head", nil)
		request.SetPathValue("id", sessionID)
		handler.HandleSessionHead(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var payload map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
		require.Contains(t, payload, "topology")
		require.Nil(t, payload["topology"])
	})

	t.Run("topology read fails", func(t *testing.T) {
		rt := &headRuntime{topologyErr: http.ErrHandlerTimeout}
		handler, sessionID := newHeadFixture(t, rt)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head", nil)
		request.SetPathValue("id", sessionID)
		handler.HandleSessionHead(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
		require.Nil(t, payload["topology"])
	})
}

// recoveryFlagRuntimeNoTopology is a runtime that supports nothing optional:
// the head still answers, with the optional parts left empty.
type recoveryFlagRuntimeNoTopology struct{ recoveryFlagRuntime }

func (r *recoveryFlagRuntimeNoTopology) RecoveryStatus(context.Context, string) (types.RecoveryStatus, error) {
	return types.RecoveryStatus{}, nil
}

// The first screen passes the task filter through, the same line /topology and
// /record draw it on.
func TestSessionHeadTaskScope(t *testing.T) {
	handler, sessionID := newTaskFixture(t)
	handler.runtime = &topologyFixtureRuntime{topology: taskFixtureTopology()}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head?task_key=task-a", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var payload map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	task, ok := payload["task"].(map[string]any)
	require.True(t, ok, "the head must carry the task header for a task view")
	require.Equal(t, "task-a", task["task_key"])
	topology, ok := payload["topology"].(map[string]any)
	require.True(t, ok)
	teams, _ := topology["teams"].([]any)
	for _, raw := range teams {
		team, _ := raw.(map[string]any)
		require.NotEqual(t, "other", team["name"], "another task's team stays out of the scoped topology")
	}

	unknown := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head?task_key=task-zzz", nil)
	badReq.SetPathValue("id", sessionID)
	handler.HandleSessionHead(unknown, badReq)
	require.Equal(t, http.StatusNotFound, unknown.Code)
}

// A first screen that would exceed the 256KB cap still fits: the turn page is
// trimmed (and the older turns are reported in omitted_turns) and the links
// describe only the turns on the page.
func TestSessionHeadFitsTheSizeCap(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_head_big"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	appendEvent := func(eventType, turnID string, payload map[string]any) {
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID, CreatedAt: at},
			Payload:     payload,
		})
		require.NoError(t, err)
	}
	appendEvent(types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle, Title: "BIG"},
	})
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("ft_%02d", i)
		turn := types.FlowTurn{ID: id, FlowSessionID: sessionID, Origin: "user", Input: "Q " + id}
		appendEvent(types.EventFlowTurnStarted, id, map[string]any{"input": turn.Input, "turn": turn})
		for j := 0; j < 4; j++ {
			appendEvent(types.EventAgentModelResponse, id, map[string]any{
				"model": "gpt-4o", "round": j,
				"text": strings.Repeat("A", 12000),
			})
		}
		appendEvent(types.EventFlowTurnEnded, id, map[string]any{
			"turn": turn, "origin": "user", "reply": strings.Repeat("B", 12000),
		})
	}

	rt := &headRuntime{topology: types.FlowTopology{FlowID: "demo"}}
	handler := NewRuntimeHandlerWithSessionsAndTasks(rt, writer, nil, nil)
	handler.SetFileStore(files)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head?limit_turns=10", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	body := recorder.Body.Bytes()
	require.LessOrEqual(t, len(body), headMaxBytes, "the first screen must stay within 256KB")
	require.NotContains(t, string(body), `"truncated"`, "the cap is reported as omitted, not truncated")

	var payload struct {
		Turns        []any `json:"turns"`
		OmittedTurns int   `json:"omitted_turns"`
		Page         struct {
			HasMoreBefore bool  `json:"has_more_before"`
			OldestFirst   int64 `json:"oldest_first_seq"`
		} `json:"page"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Less(t, len(payload.Turns), 10, "the turn page was trimmed to fit the cap")
	require.Greater(t, payload.OmittedTurns, 0, "the head says how many turns were left out")
	require.True(t, payload.Page.HasMoreBefore, "older turns stay a request away")
	require.Greater(t, payload.Page.OldestFirst, int64(0))
}

// A small conversation is not trimmed: the cap only takes effect when the body
// would actually exceed it.
func TestSessionHeadSmallConversationIsNotTrimmed(t *testing.T) {
	rt := &headRuntime{topology: types.FlowTopology{FlowID: "demo"}}
	handler, sessionID := newHeadFixture(t, rt)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.LessOrEqual(t, len(recorder.Body.Bytes()), headMaxBytes)

	var payload struct {
		Turns        []any `json:"turns"`
		OmittedTurns int   `json:"omitted_turns"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, 1, len(payload.Turns))
	require.Zero(t, payload.OmittedTurns, "a small session keeps every turn")
}

// The links travel narrowed to the turns on the page: a long session does not
// ship every turn's parents and call->agent labels on a ten-turn page.
func TestSessionHeadNarrowsTurnLinks(t *testing.T) {
	handler, sessionID := newHeadFixture(t, &headRuntime{topology: types.FlowTopology{FlowID: "demo"}})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/head?limit_turns=1", nil)
	request.SetPathValue("id", sessionID)
	handler.HandleSessionHead(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload struct {
		TurnParents map[string]string `json:"turn_parents"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	for child, parent := range payload.TurnParents {
		require.True(t, child == "ft_1" || parent == "ft_1",
			"turn_parents must only name the selected turn (got %s->%s)", child, parent)
	}
}
