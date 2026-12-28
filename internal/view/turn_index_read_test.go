package view

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type recordingFileStore struct {
	*storage.FileStoreImpl
	mu       sync.Mutex
	reads    map[string]int
	ranges   map[string]int
	sizes    map[string]int
	opens    map[string]int
	readFrom map[string]int
}

func newRecordingFileStore(inner *storage.FileStoreImpl) *recordingFileStore {
	return &recordingFileStore{FileStoreImpl: inner,
		reads: map[string]int{}, ranges: map[string]int{}, sizes: map[string]int{}, opens: map[string]int{}, readFrom: map[string]int{}}
}

func (r *recordingFileStore) bump(bucket map[string]int, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket[path]++
}

func (r *recordingFileStore) Read(path string) ([]byte, error) {
	r.bump(r.reads, path)
	return r.FileStoreImpl.Read(path)
}

func (r *recordingFileStore) ReadRange(path string, offset, length int64) ([]byte, error) {
	r.bump(r.ranges, path)
	return r.FileStoreImpl.ReadRange(path, offset, length)
}

func (r *recordingFileStore) Size(path string) (int64, error) {
	r.bump(r.sizes, path)
	return r.FileStoreImpl.Size(path)
}

func (r *recordingFileStore) ReadFrom(path string, offset int64) ([]byte, error) {
	r.bump(r.readFrom, path)
	return r.FileStoreImpl.ReadFrom(path, offset)
}

func (r *recordingFileStore) OpenRead(path string) (io.ReadCloser, error) {
	r.bump(r.opens, path)
	return r.FileStoreImpl.OpenRead(path)
}

func (r *recordingFileStore) count(bucket map[string]int, path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bucket[path]
}

func newIndexedTurnFixture(t *testing.T) (*Handler, *recordingFileStore, string) {
	t.Helper()
	store := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(store)
	const sessionID = "fs_turn_index"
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
		"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle},
	})
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "问一"}
	appendEvent(types.EventFlowTurnStarted, "ft_1", map[string]any{"input": turn.Input, "turn": turn})
	appendEvent(types.EventAgentModelResponse, "ft_1", map[string]any{"model": "gpt-4o", "reply": "答一", "round": 0})
	appendEvent(types.EventFlowTurnEnded, "ft_1", map[string]any{"turn": turn, "origin": "user", "reply": "答一"})
	turn2 := types.FlowTurn{ID: "ft_2", FlowSessionID: sessionID, Origin: "user", Input: "问二"}
	appendEvent(types.EventFlowTurnStarted, "ft_2", map[string]any{"input": turn2.Input, "turn": turn2})
	appendEvent(types.EventFlowTurnEnded, "ft_2", map[string]any{"turn": turn2, "origin": "user", "reply": "答二"})

	records := newRecordingFileStore(store)
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, storage.NewJSONLSessionWriter(records), nil, nil)
	handler.SetFileStore(records)
	return handler, records, sessionID
}

func readTurnEvents(t *testing.T, handler *Handler, sessionID, turnID, query string) ([]byte, int) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/api/sessions/"+sessionID+"/turns/"+turnID+"/events?limit=100"+query, nil)
	request.SetPathValue("id", sessionID)
	request.SetPathValue("turn_id", turnID)
	handler.HandleTurnEvents(recorder, request)
	return recorder.Body.Bytes(), recorder.Code
}

func TestHandleTurnEventsReadsByIndexRange(t *testing.T) {
	handler, records, sessionID := newIndexedTurnFixture(t)
	flowPath := filepath.Join(".agents", "data", "sessions", sessionID, "flow.jsonl")

	// First read: the session has no derived rows yet, so the range lookup
	// refreshes them from the logs and the turn is served through ReadRange
	// without replaying the whole layer.
	foldedBody, code := readTurnEvents(t, handler, sessionID, "ft_1", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(foldedBody), "答一")
	require.Equal(t, 0, records.count(records.readFrom, flowPath), "the turn is served without a whole-log replay")
	require.Equal(t, 0, records.count(records.reads, flowPath), "no whole-file Read of the flow log")
	beforeRanges := records.count(records.ranges, flowPath)
	require.Positive(t, beforeRanges, "the events come from ReadRange")

	_, err := sessionlist.ReindexSessions(records, sessionlist.SessionsDir)
	require.NoError(t, err)
	indexedBody, code := readTurnEvents(t, handler, sessionID, "ft_1", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, 0, records.count(records.readFrom, flowPath), "the indexed read must not replay the whole flow log")
	require.Equal(t, 0, records.count(records.reads, flowPath), "the indexed read must not call Read on the flow log")
	require.Greater(t, records.count(records.ranges, flowPath), beforeRanges, "the events come from ReadRange")

	var folded, indexed struct {
		Events []eventView `json:"events"`
	}
	require.NoError(t, json.Unmarshal(foldedBody, &folded))
	require.NoError(t, json.Unmarshal(indexedBody, &indexed))
	require.Equal(t, len(folded.Events), len(indexed.Events))
	for i := range folded.Events {
		require.Equal(t, folded.Events[i].Seq, indexed.Events[i].Seq)
		require.Equal(t, folded.Events[i].Type, indexed.Events[i].Type)
	}

	body, code := readTurnEvents(t, handler, sessionID, "ft_2", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(body), "答二")
}

func TestHandleTurnEventsFallsBackOnTruncatedIndex(t *testing.T) {
	handler, records, sessionID := newIndexedTurnFixture(t)
	_, err := sessionlist.ReindexSessions(records, sessionlist.SessionsDir)
	require.NoError(t, err)

	indexPath := ".agents/data/sessions/" + sessionID + "/flow.jsonl.idx"
	raw, err := records.FileStoreImpl.Read(indexPath)
	require.NoError(t, err)
	require.Greater(t, len(raw), 24)
	require.NoError(t, records.FileStoreImpl.Write(indexPath, raw[:len(raw)-24]))

	require.NotPanics(t, func() {
		body, code := readTurnEvents(t, handler, sessionID, "ft_1", "")
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, string(body), "答一")
	})
}

func TestHandleTurnEventsOldSessionFallsBack(t *testing.T) {
	handler, sessionID, root := oldFormatSession(t)
	body, code := readTurnEvents(t, handler, sessionID, "ft_1", "")
	require.Equal(t, http.StatusOK, code)
	require.True(t, strings.Contains(string(body), "旧回答"), string(body))
	_ = root
}
