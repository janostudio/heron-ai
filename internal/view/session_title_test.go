package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func newTitleHandler(t *testing.T) (*Handler, storage.SessionWriter) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	if _, err := writer.Append(context.Background(), "fs-title", storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-title"},
		Payload: map[string]any{"session": map[string]any{
			"id": "fs-title", "flow_id": "default", "status": "idle",
			"created_at": "2026-11-01T00:00:00Z",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return NewRuntimeHandlerWithSessions(&handlerFlowRuntime{}, writer), writer
}

// A rename is an event: the title rides the session's own history, so replay and
// the list see it without a second store to keep in step.
func TestHandleSessionTitleAppendsTheName(t *testing.T) {
	handler, writer := newTitleHandler(t)
	rec := patchSessionRequest(t, handler, "fs-title", `{"title":"  发布前检查  "}`)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"title":"发布前检查"`, "the response echoes what was stored")

	replay, err := writer.Replay(context.Background(), "fs-title")
	require.NoError(t, err)
	last := replay.Events[len(replay.Events)-1]
	require.Equal(t, types.EventFlowSessionUpdated, last.Type)
	session, _ := last.Payload["session"].(map[string]any)
	require.Equal(t, "发布前检查", session["title"], "the name is trimmed before it is stored")
	require.Equal(t, "default", session["flow_id"], "the rename carries the session forward")
	require.Equal(t, "idle", session["status"])
}

// A session's origin is written with its creation event only. The rename has
// to carry those fields forward: the reader that takes the latest session
// payload alone no longer sees the creation event.
func TestHandleSessionTitleKeepsSourceFields(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	if _, err := writer.Append(context.Background(), "fs-sourced", storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-sourced"},
		Payload: map[string]any{"session": map[string]any{
			"id": "fs-sourced", "flow_id": "default", "status": "idle",
			"created_at": "2026-11-01T00:00:00Z",
			"source":     "im:chat",
			"source_ref": "conv-1",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	handler := NewRuntimeHandlerWithSessions(&handlerFlowRuntime{}, writer)

	rec := patchSessionRequest(t, handler, "fs-sourced", `{"title":"renamed"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	replay, err := writer.Replay(context.Background(), "fs-sourced")
	require.NoError(t, err)
	last := replay.Events[len(replay.Events)-1]
	session, _ := last.Payload["session"].(map[string]any)
	require.Equal(t, "im:chat", session["source"])
	require.Equal(t, "conv-1", session["source_ref"])
}

func TestHandleSessionTitleRejectsLongNames(t *testing.T) {
	handler, _ := newTitleHandler(t)
	long, _ := json.Marshal(map[string]any{"title": strings.Repeat("长", 200)})

	rec := patchSessionRequest(t, handler, "fs-title", string(long))

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "120")
}

func TestHandleSessionTitleNeedsASession(t *testing.T) {
	handler, _ := newTitleHandler(t)
	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/api/sessions/", strings.NewReader(`{"title":"x"}`))
	request.SetPathValue("id", "")

	handler.HandlePatchSession(rec, request)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid session id")
}

func TestHandleSessionTitleUnknownSessionIs404(t *testing.T) {
	handler, _ := newTitleHandler(t)

	rec := patchSessionRequest(t, handler, "fs-missing", `{"title":"x"}`)

	require.Equal(t, http.StatusNotFound, rec.Code)
}
