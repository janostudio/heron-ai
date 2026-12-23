package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
)

func newArchiveFixture(t *testing.T) (*Handler, storage.FileStore, string) {
	t.Helper()
	dir := t.TempDir()
	files := storage.NewFileStore(dir)
	sessionDir := sessionlist.SessionsDir + "/fs_test_session"
	require.NoError(t, files.Write(sessionDir+"/flow.jsonl", []byte("{\"type\":\"session.created\"}\n")))
	handler := &Handler{}
	handler.SetFileStore(files)
	return handler, files, sessionDir
}

func patchSessionRequest(t *testing.T, handler *Handler, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/api/sessions/placeholder", strings.NewReader(body))
	request.SetPathValue("id", id)
	handler.HandlePatchSession(recorder, request)
	return recorder
}

func TestHandleArchiveWritesAndRemovesMarker(t *testing.T) {
	handler, files, dir := newArchiveFixture(t)

	recorder := patchSessionRequest(t, handler, "fs_test_session", `{"archived":true}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.True(t, files.Exists(dir+"/"+sessionlist.ArchiveMarker))
	// Archiving is the moment the log stops growing, so it is also the moment it
	// is compressed: nothing will append to it from here.
	require.False(t, files.Exists(dir+"/flow.jsonl"), "the plain log is packed")
	require.True(t, files.Exists(dir+"/flow.jsonl"+storage.PackedSuffix))

	recorder = patchSessionRequest(t, handler, "fs_test_session", `{"archived":false}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.False(t, files.Exists(dir+"/"+sessionlist.ArchiveMarker))
	require.True(t, files.Exists(dir+"/flow.jsonl"), "un-archiving restores the log")
	require.False(t, files.Exists(dir+"/flow.jsonl"+storage.PackedSuffix))
}

// The id becomes a path segment, so a traversal attempt has to be rejected
// before the marker path is built.
func TestHandleArchiveRejectsUnsafeID(t *testing.T) {
	handler, files, _ := newArchiveFixture(t)

	for _, id := range []string{"../escape", "fs_test/../other", "", "fs test"} {
		recorder := patchSessionRequest(t, handler, id, `{"archived":true}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, "id %q must be rejected", id)
	}
	require.False(t, files.Exists("../escape"))
}

func TestHandleArchiveRequiresExistingSession(t *testing.T) {
	handler, _, _ := newArchiveFixture(t)

	recorder := patchSessionRequest(t, handler, "fs_missing", `{"archived":true}`)
	require.Equal(t, http.StatusNotFound, recorder.Code)
}

func TestHandlePatchSessionRequiresAField(t *testing.T) {
	handler, _, _ := newArchiveFixture(t)

	recorder := patchSessionRequest(t, handler, "fs_test_session", `{}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code)

	recorder = patchSessionRequest(t, handler, "fs_test_session", `{"title":"x","archived":true}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestHandleArchiveWithoutStore(t *testing.T) {
	handler := &Handler{}

	recorder := patchSessionRequest(t, handler, "fs_test_session", `{"archived":true}`)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}

// Archived conversations are read when their section is opened: the polled
// list carries the active ones and the archived count.
func TestSessionListSplitsArchivedForSecondFetch(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	for _, id := range []string{"fs_active", "fs_archived"} {
		require.NoError(t, files.Write(sessionlist.SessionsDir+"/"+id+"/flow.jsonl",
			[]byte("{\"type\":\"session.created\"}\n")))
	}
	require.NoError(t, files.Write(sessionlist.SessionsDir+"/fs_archived/"+sessionlist.ArchiveMarker, []byte("now\n")))
	handler := &Handler{}
	handler.SetFileStore(files)

	list := func(query string) ([]sessionRow, int) {
		recorder := httptest.NewRecorder()
		handler.HandleSessionList(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions"+query, nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		var payload struct {
			Sessions      []sessionRow `json:"sessions"`
			ArchivedCount int          `json:"archived_count"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
		return payload.Sessions, payload.ArchivedCount
	}

	rows, archivedCount := list("")
	require.Len(t, rows, 1, "the default list holds the active conversations only")
	require.Equal(t, "fs_active", rows[0].ID)
	require.Equal(t, 1, archivedCount, "the count still travels with the list")

	rows, _ = list("?archived=1")
	require.Len(t, rows, 1)
	require.Equal(t, "fs_archived", rows[0].ID)
	require.True(t, rows[0].Archived)

	rows, _ = list("?include_archived=1")
	require.Len(t, rows, 2)
}

type busyRecordingRuntime struct {
	unconfiguredRuntime
	batchCalls int
	busyCalls  int
	busy       map[string]bool
}

func (b *busyRecordingRuntime) SessionBusy(_ context.Context, _ string) bool {
	b.busyCalls++
	return false
}

func (b *busyRecordingRuntime) BusySessions(_ context.Context, ids []string) map[string]bool {
	b.batchCalls++
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if b.busy[id] {
			out[id] = true
		}
	}
	return out
}

// The list asks "is anything running" for every row in one pass: asking per
// session reads the durable task store once per row.
func TestSessionListAsksBusyOnceForTheWholeList(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	for _, id := range []string{"fs_busy", "fs_idle", "fs_archived"} {
		require.NoError(t, files.Write(sessionlist.SessionsDir+"/"+id+"/flow.jsonl",
			[]byte("{\"type\":\"session.created\"}\n")))
	}
	require.NoError(t, files.Write(sessionlist.SessionsDir+"/fs_archived/"+sessionlist.ArchiveMarker, []byte("now\n")))
	rt := &busyRecordingRuntime{busy: map[string]bool{"fs_busy": true}}
	handler := NewRuntimeHandler(rt)
	handler.SetFileStore(files)

	recorder := httptest.NewRecorder()
	handler.HandleSessionList(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload struct {
		Sessions []sessionRow `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Len(t, payload.Sessions, 2, "the archived row is not in the active list")
	require.Equal(t, 1, rt.batchCalls, "one busy answer for the whole list")
	require.Zero(t, rt.busyCalls, "and no per-session scan behind it")
	states := make(map[string]string, len(payload.Sessions))
	for _, row := range payload.Sessions {
		states[row.ID] = row.State
	}
	require.Equal(t, string(sessionlist.StateRunning), states["fs_busy"])
	require.NotEqual(t, string(sessionlist.StateRunning), states["fs_idle"])
}

func TestHandleArchiveInvokesSessionCleaner(t *testing.T) {
	handler, _, _ := newArchiveFixture(t)
	var cleaned string
	handler.SetSessionCleaner(func(_ context.Context, id string) error {
		cleaned = id
		return nil
	})

	recorder := patchSessionRequest(t, handler, "fs_test_session", `{"archived":true}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "fs_test_session", cleaned)

	cleaned = ""
	recorder = patchSessionRequest(t, handler, "fs_test_session", `{"archived":false}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, cleaned, "un-archiving does not discard session artifacts")
}
