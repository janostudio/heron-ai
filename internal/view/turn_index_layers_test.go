package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// layeredTurnFixture writes a v2 session whose turn spans the flow, team and
// agent layers: an unfinished user turn plus a dispatched continuation turn.
func layeredTurnFixture(t *testing.T, finished bool) (*Handler, *recordingFileStore, string) {
	t.Helper()
	store := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(store)
	const sessionID = "fs_layered_turn"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	appendLayer := func(layer storage.EventLayer, event storage.SessionEvent) {
		event.FlowSessionID = sessionID
		if event.CreatedAt.IsZero() {
			event.CreatedAt = at
		}
		_, err := writer.Append(ctx, sessionID, layer, event)
		require.NoError(t, err)
	}
	appendLayer(storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle}},
	})
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "问"}
	appendLayer(storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": turn.Input, "turn": turn},
	})
	// A dispatched continuation: no user origin, no explicit cause — the fold
	// resolves it under the user turn (the same rule the index uses).
	cont := types.FlowTurn{ID: "ft_2", FlowSessionID: sessionID, Origin: "resume", Input: "继续"}
	appendLayer(storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_2"},
		Payload:     map[string]any{"input": cont.Input, "turn": cont},
	})
	// Team and agent layer events of the continuation turn.
	appendLayer(storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowTurnID: "ft_2",
			TeamSessionID: sessionID + ":worker:1", TeamTurnID: "tt_2", TeamID: "worker",
		},
		Payload: map[string]any{"input": "dispatch"},
	})
	appendLayer(storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventAgentTurnStarted, FlowTurnID: "ft_2",
			TeamSessionID: sessionID + ":worker:1", TeamTurnID: "tt_2", CallTurnID: "tt_2:worker:call:1",
			CallID: "call:1", CallType: types.CallAgent,
		},
		Payload: map[string]any{"input": "run"},
	})
	if finished {
		appendLayer(storage.LayerAgent, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventAgentTurnCompleted, FlowTurnID: "ft_2",
				TeamSessionID: sessionID + ":worker:1", TeamTurnID: "tt_2", CallTurnID: "tt_2:worker:call:1",
			},
			Payload: map[string]any{},
		})
		appendLayer(storage.LayerTeam, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventTeamTurnEnded, FlowTurnID: "ft_2",
				TeamSessionID: sessionID + ":worker:1", TeamTurnID: "tt_2", TeamID: "worker",
			},
			Payload: map[string]any{"stop_reason": "end_turn"},
		})
		appendLayer(storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_2"},
			Payload:     map[string]any{"turn": cont, "origin": "resume", "reply": "继续完成"},
		})
		appendLayer(storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_1"},
			Payload:     map[string]any{"turn": turn, "origin": "user", "reply": "答"},
		})
	}
	records := newRecordingFileStore(store)
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, storage.NewJSONLSessionWriter(records), nil, nil)
	handler.SetFileStore(records)
	return handler, records, sessionID
}

func readTurnEventsRaw(t *testing.T, handler *Handler, sessionID, turnID string) []byte {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/api/sessions/"+sessionID+"/turns/"+turnID+"/events?limit=100", nil)
	request.SetPathValue("id", sessionID)
	request.SetPathValue("turn_id", turnID)
	handler.HandleTurnEvents(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	return recorder.Body.Bytes()
}

func turnEventSeqs(t *testing.T, body []byte) []int64 {
	t.Helper()
	var parsed struct {
		Events []eventView `json:"events"`
	}
	require.NoError(t, json.Unmarshal(body, &parsed))
	out := make([]int64, 0, len(parsed.Events))
	for _, event := range parsed.Events {
		out = append(out, event.Seq)
	}
	return out
}

// An unfinished turn whose team/agent events live in other layers reads the
// same events through the index range as through the folding path.
func TestHandleTurnEventsLayeredUnfinishedTurn(t *testing.T) {
	handler, records, sessionID := layeredTurnFixture(t, false)

	folded := readTurnEventsRaw(t, handler, sessionID, "ft_1")
	require.Equal(t, []int64{2, 3, 4, 5}, turnEventSeqs(t, folded),
		"the fold groups the continuation turn and its team/agent events under the user turn")

	_, err := sessionlist.ReindexSessions(records, sessionlist.SessionsDir)
	require.NoError(t, err)
	flowPath := filepath.Join(".agents", "data", "sessions", sessionID, "flow.jsonl")
	beforeReads := records.count(records.reads, flowPath)
	beforeRanges := records.count(records.ranges, flowPath)

	indexed := readTurnEventsRaw(t, handler, sessionID, "ft_1")
	require.Equal(t, folded, indexed, "the indexed read must match the folding path event for event")
	require.Equal(t, beforeReads, records.count(records.reads, flowPath), "no whole-log read on the indexed path")
	require.Greater(t, records.count(records.ranges, flowPath), beforeRanges, "the events come from ReadRange")
}

// A finished layered turn: the range written to turn_index covers the team and
// agent layer seqs too, and the endpoint agrees with the folding path.
func TestHandleTurnEventsLayeredFinishedTurnMatchesFold(t *testing.T) {
	handler, records, sessionID := layeredTurnFixture(t, true)

	folded := readTurnEventsRaw(t, handler, sessionID, "ft_1")
	_, err := sessionlist.ReindexSessions(records, sessionlist.SessionsDir)
	require.NoError(t, err)
	rng, ok := sessionlist.TurnRangeFor(records, sessionID, "ft_1")
	require.True(t, ok)
	require.Equal(t, int64(2), rng.FirstSeq)
	require.Equal(t, int64(9), rng.LastSeq, "the range reaches the last team/agent layer event")
	require.Equal(t, "ft_1", rng.Root)
	require.ElementsMatch(t, []string{"ft_1", "ft_2"}, rng.TurnIDs)

	indexed := readTurnEventsRaw(t, handler, sessionID, "ft_1")
	require.Equal(t, folded, indexed)
	require.Equal(t, []int64{2, 3, 4, 5, 6, 7, 8, 9}, turnEventSeqs(t, indexed))
}

// A stale or damaged index falls back to the folding path with the same events.
func TestHandleTurnEventsLayeredFallbackOnStaleIndex(t *testing.T) {
	handler, records, sessionID := layeredTurnFixture(t, false)
	_, err := sessionlist.ReindexSessions(records, sessionlist.SessionsDir)
	require.NoError(t, err)
	folded := readTurnEventsRaw(t, handler, sessionID, "ft_1")

	// Break the index: truncate the byte offset index of the flow layer.
	indexPath := ".agents/data/sessions/" + sessionID + "/flow.jsonl.idx"
	raw, err := records.FileStoreImpl.Read(indexPath)
	require.NoError(t, err)
	require.Greater(t, len(raw), 24)
	require.NoError(t, records.FileStoreImpl.Write(indexPath, raw[:len(raw)-24]))

	require.NotPanics(t, func() {
		body := readTurnEventsRaw(t, handler, sessionID, "ft_1")
		require.Equal(t, folded, body, "a damaged index falls back to the fold and answers the same")
	})
}
