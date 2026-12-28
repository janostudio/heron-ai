package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// bigCallResultEvent is a team_turn.ended-shaped event whose payload carries
// the large subtrees the summary projection is meant to drop.
func bigCallResultEvent(messages int) storage.SessionEvent {
	chatter := make([]any, 0, messages)
	for i := 0; i < messages; i++ {
		chatter = append(chatter, map[string]any{
			"role": "assistant",
			"text": strings.Repeat("过程", 200),
		})
	}
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Seq:           7,
			Type:          types.EventTeamTurnEnded,
			FlowTurnID:    "ft_1",
			TeamSessionID: "fs_x:worker:1",
			TeamTurnID:    "tt_1",
			CreatedAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		Payload: map[string]any{
			"team_result": map[string]any{
				"reply":    "done",
				"messages": chatter,
				"turn":     map[string]any{"id": "tt_1"},
				"call_results": map[string]any{
					"tt_1:writer": map[string]any{
						"status":        "completed",
						"reply":         "ok",
						"messages":      chatter,
						"records":       []any{map[string]any{"name": "r"}},
						"workspace_ops": []any{map[string]any{"path": "a.go"}},
						"requests":      []any{map[string]any{"round": 0}},
						"pending_input": map[string]any{"question": "q"},
						"checkpoint": map[string]any{
							"id":            "ck_1",
							"status":        "waiting_input",
							"pending_input": map[string]any{"question": "q"},
							"messages":      chatter,
						},
					},
				},
			},
			"call_result": map[string]any{
				"status":        "waiting_input",
				"reply":         "ok",
				"messages":      chatter,
				"records":       []any{map[string]any{"name": "r"}},
				"workspace_ops": []any{map[string]any{"path": "a.go"}},
				"requests":      []any{map[string]any{"round": 0}},
				"pending_input": map[string]any{"question": "q"},
				"checkpoint": map[string]any{
					"id":            "ck_1",
					"status":        "waiting_input",
					"pending_input": map[string]any{"question": "q"},
					"messages":      chatter,
				},
			},
		},
	}
}

// TestProjectEventFields covers the three modes: summary drops the payload
// subtrees and lists them in omitted; full keeps the payload as stored; blob
// skips the size cap entirely.
func TestProjectEventFields(t *testing.T) {
	small := bigCallResultEvent(1)
	huge := bigCallResultEvent(400)

	t.Run("summary drops the payload subtrees and lists what it left out", func(t *testing.T) {
		view := projectEvent(small, fieldsSummary)
		require.False(t, view.Truncated)
		require.Contains(t, view.Omitted, "call_result.checkpoint.messages")
		require.Contains(t, view.Omitted, "call_result.messages")
		require.Contains(t, view.Omitted, "call_result.records")
		require.Contains(t, view.Omitted, "call_result.workspace_ops")
		require.Contains(t, view.Omitted, "call_result.requests")
		require.Contains(t, view.Omitted, "team_result.messages")
		require.Contains(t, view.Omitted, "team_result.call_results.tt_1:writer.checkpoint.messages")
		require.Equal(t, view.Omitted, view.Payload["omitted"], "the payload carries the same omitted list as the event view")

		call := view.Payload["call_result"].(map[string]any)
		require.Equal(t, "waiting_input", call["status"])
		checkpoint := call["checkpoint"].(map[string]any)
		require.Equal(t, "ck_1", checkpoint["id"])
		require.NotNil(t, checkpoint["pending_input"], "the pending question must survive the projection")
		require.NotContains(t, checkpoint, "messages")
		require.NotContains(t, call, "records")
		require.NotContains(t, call, "workspace_ops")
		require.NotContains(t, call, "requests")

		team := view.Payload["team_result"].(map[string]any)
		require.NotContains(t, team, "messages")
		require.Equal(t, "done", team["reply"])

		// The event's own payload is untouched: other readers share it.
		require.Contains(t, small.Payload["call_result"].(map[string]any), "records")
		require.Contains(t, small.Payload["call_result"].(map[string]any)["checkpoint"].(map[string]any), "messages")
		require.Contains(t, small.Payload["team_result"].(map[string]any), "messages")
	})

	t.Run("summary on a huge payload stays under the cap", func(t *testing.T) {
		view := projectEvent(huge, fieldsSummary)
		require.False(t, view.Truncated, "the dropped subtrees cannot push the summary past the cap")
		encoded, err := json.Marshal(view)
		require.NoError(t, err)
		require.Less(t, len(encoded), maxPayloadBytes)
		require.NotContains(t, string(encoded), "过程")
	})

	t.Run("full returns the payload as stored and truncates over the cap", func(t *testing.T) {
		view := projectEvent(small, fieldsFull)
		require.False(t, view.Truncated)
		require.Contains(t, view.Payload["call_result"].(map[string]any), "records")
		require.Empty(t, view.Omitted)

		big := projectEvent(huge, fieldsFull)
		require.True(t, big.Truncated)
		require.Equal(t, true, big.Payload["truncated"])
		require.Nil(t, big.Omitted, "a size-cap cut is truncated, not a projection omission")
		require.NotContains(t, big.Payload, "call_result")
	})

	t.Run("blob bypasses the cap and returns the payload body", func(t *testing.T) {
		view := projectEvent(huge, fieldsBlob)
		require.False(t, view.Truncated, "blob is the on-demand read: it must not be truncated")
		call := view.Payload["call_result"].(map[string]any)
		require.Contains(t, call, "checkpoint")
		checkpoint := call["checkpoint"].(map[string]any)
		require.Len(t, checkpoint["messages"], 400)
		require.Contains(t, view.Payload["team_result"].(map[string]any), "messages")
	})
}

// TestEventFieldModeFrom covers the query spellings and the rejection.
func TestEventFieldModeFrom(t *testing.T) {
	cases := []struct {
		query string
		want  eventFieldMode
		err   bool
	}{
		{"", fieldsSummary, false},
		{"fields=summary", fieldsSummary, false},
		{"fields=full", fieldsFull, false},
		{"fields=blob", fieldsBlob, false},
		{"with_blob=1", fieldsBlob, false},
		{"fields=full&with_blob=1", fieldsBlob, false},
		{"fields=everything", "", true},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/x?"+tc.query, nil)
		got, err := eventFieldModeFrom(r.URL.Query())
		if tc.err {
			require.Error(t, err, tc.query)
			continue
		}
		require.NoError(t, err, tc.query)
		require.Equal(t, tc.want, got, tc.query)
	}
}

// TestTurnEventsHonourFields: the turn endpoint is the on-demand path, so it
// takes fields on its own: default summary, full on request, blob for the body.
func TestTurnEventsHonourFields(t *testing.T) {
	handler, sessionID := newTurnFixtureWithResult(t, bigCallResultEvent(400))

	get := func(query string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet,
			"/api/sessions/"+sessionID+"/turns/ft_1/events?limit=100&"+query, nil)
		request.SetPathValue("id", sessionID)
		request.SetPathValue("turn_id", "ft_1")
		recorder := httptest.NewRecorder()
		handler.HandleTurnEvents(recorder, request)
		return recorder
	}

	summary := get("")
	require.Equal(t, http.StatusOK, summary.Code)
	require.Contains(t, summary.Body.String(), "\"omitted\"", "the default turn page lists the fields it left out")
	require.NotContains(t, summary.Body.String(), strings.Repeat("过程", 20))

	full := get("fields=full")
	require.Equal(t, http.StatusOK, full.Code)
	require.Contains(t, full.Body.String(), "\"truncated\":true", "the >256KB payload is cut in full mode")

	blob := get("fields=blob")
	require.Equal(t, http.StatusOK, blob.Code)
	require.Contains(t, blob.Body.String(), strings.Repeat("过程", 20), "blob returns the payload body")
	require.NotContains(t, blob.Body.String(), "\"truncated\":true")

	bad := get("fields=nope")
	require.Equal(t, http.StatusBadRequest, bad.Code)
}

// TestRecordPageSummaryIsWhatTheBudgetMeasures: a turn carrying one huge
// payload must not be folded when the projected page it sends is tiny.
func TestRecordPageSummaryIsWhatTheBudgetMeasures(t *testing.T) {
	handler, sessionID := newTurnFixtureWithResult(t, bigCallResultEvent(400))

	recorder := httptest.NewRecorder()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/api/sessions/"+sessionID+"/record?limit_turns=1&max_events=200&max_bytes=32768", nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload recordPagePayload
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Len(t, payload.Turns, 1)
	require.False(t, payload.Turns[0].Folded, "the budget must be measured on the projected bytes, not the stored payload")
	require.NotContains(t, recorder.Body.String(), strings.Repeat("过程", 20))
}

func newTurnFixtureWithResult(t *testing.T, result storage.SessionEvent) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_projection"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	appendEvent := func(event storage.SessionEvent) {
		event.FlowSessionID = sessionID
		if event.CreatedAt.IsZero() {
			event.CreatedAt = at
		}
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, event)
		require.NoError(t, err)
	}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle}},
	})
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "查一下"}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": turn.Input, "turn": turn},
	})
	result.Seq = 0
	result.FlowTurnID = "ft_1"
	result.Type = types.EventTeamTurnEnded
	appendEvent(result)
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"turn": turn, "origin": "user", "reply": "完成"},
	})
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}
