package view

import (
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
