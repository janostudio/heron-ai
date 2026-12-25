package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// statusOnlyRuntime tracks which status query the handlers use: the cheap
// SessionStatus is what /status and /state must reach for, not Status.
type statusOnlyRuntime struct {
	mockRuntime
	sessionStatusCalls int
	pureResult         types.FlowSession
}

func (r *statusOnlyRuntime) SessionStatus(ctx context.Context, sessionID string) (types.FlowSession, error) {
	r.sessionStatusCalls++
	return r.pureResult, r.statusErr
}

func TestHandleStatusAndStateUsePureSessionStatus(t *testing.T) {
	rt := &statusOnlyRuntime{
		pureResult: types.FlowSession{ID: "s1", Status: types.SessionIdle},
	}
	h := NewRuntimeHandler(rt)

	statusRec := httptest.NewRecorder()
	h.HandleStatus(statusRec, sessionRequest(http.MethodGet, "s1", "status", ""))
	require.Equal(t, http.StatusOK, statusRec.Code)
	require.Equal(t, 1, rt.sessionStatusCalls)
	require.Equal(t, 0, rt.statusCalls, "HandleStatus must not fall back to RecoveryStatus-backed Status")

	stateRec := httptest.NewRecorder()
	h.HandleResult(stateRec, sessionRequest(http.MethodGet, "s1", "state", ""))
	require.Equal(t, http.StatusOK, stateRec.Code)
	require.Equal(t, 2, rt.sessionStatusCalls)
	require.Equal(t, 0, rt.statusCalls)
}

// Runtimes that only implement the base FlowRuntime interface still answer
// through Status.
func TestSessionStatusFallsBackToStatus(t *testing.T) {
	rt := &mockRuntime{statusResult: types.FlowSession{ID: "s1", Status: types.SessionIdle}}
	h := NewRuntimeHandler(rt)
	rec := httptest.NewRecorder()
	h.HandleStatus(rec, sessionRequest(http.MethodGet, "s1", "status", ""))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, rt.statusCalls)
}

// /record asks the runtime for the session line via the pure query only.
func TestHandleRecordUsesPureSessionStatus(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	ctx := context.Background()
	const sessionID = "fs_record_pure"
	_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload: map[string]any{"session": types.FlowSession{
			ID: sessionID, FlowID: "demo", Status: types.SessionCreated,
		}},
	})
	require.NoError(t, err)

	rt := &statusOnlyRuntime{pureResult: types.FlowSession{ID: sessionID, Status: types.SessionRunning}}
	h := NewRuntimeHandlerWithSessions(rt, writer)
	h.SetFileStore(files)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record", nil)
	req.SetPathValue("id", sessionID)
	h.HandleRecord(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	session, ok := body["session"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, string(types.SessionRunning), session["status"])
	require.Equal(t, 1, rt.sessionStatusCalls)
	require.Equal(t, 0, rt.statusCalls)
}

// The shared budget must drive eviction on both caches in production wiring:
// the storage writer (replays) and the record cache charge the same instance,
// and a eviction drops the entries on both sides instead of only counting.
func TestSharedBudgetEvictionDropsWriterReplayAndRecordCache(t *testing.T) {
	root := t.TempDir()
	fileStore := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriterWithBudget(fileStore, storage.DefaultMemoryBudget())
	ctx := context.Background()
	sessionID := "fs_shared_budget"

	_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle}},
	})
	require.NoError(t, err)

	handler := &Handler{sessions: writer, files: fileStore, records: newRecordCache()}
	facts, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, facts.Events, 1)

	budget := storage.DefaultMemoryBudget()
	usedAfter := budget.Used()
	require.Greater(t, usedAfter, int64(0), "both caches must charge the shared budget")

	_, ok := handler.records.get(sessionID, 1)
	require.True(t, ok, "the record cache must be populated")
	before, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, before.Events, 1)

	// Fill the whole budget with a probe charge: every other charge is evicted.
	probe := "record-budget-probe"
	require.True(t, budget.Register(probe, budget.Limit()))
	t.Cleanup(func() { budget.Evict(probe) })

	_, ok = handler.records.get(sessionID, 1)
	if ok {
		t.Fatal("the record cache entry must be dropped when the shared budget evicts it")
	}
	handler.records.mu.Lock()
	_, stillThere := handler.records.entries[sessionID]
	handler.records.mu.Unlock()
	if stillThere {
		t.Fatal("the record cache must not keep the evicted entry")
	}

	// The writer's cached replay must be gone too: the next Replay re-reads the
	// file and yields a different backing slice than the evicted one.
	after, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, after.Events, 1)
	require.NotSame(t, &before.Events[0], &after.Events[0], "an evicted replay is re-read, not served from the dropped state")
}
