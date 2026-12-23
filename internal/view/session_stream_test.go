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

func newSessionStateFixture(t *testing.T) (*Handler, *storage.JSONLSessionWriter, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_state_fixture"
	ctx := context.Background()
	appendEvent := func(eventType, turnID string, payload map[string]any) {
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID},
			Payload:     payload,
		})
		require.NoError(t, err)
	}
	appendEvent(types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle, Title: "初始标题"},
	})
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "第一问"}
	appendEvent(types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "第一问", "turn": turn})
	appendEvent(types.EventFlowTurnEnded, "ft_1", map[string]any{"turn": turn, "origin": "user", "reply": "第一答"})

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	handler.streamHeartbeat = 20 * time.Millisecond
	return handler, writer, sessionID
}

// The compact poll and the full list must state the same thing: a row that
// reads "running" in one and "done" in the other would be the drift both
// surfaces were unified to prevent.
func TestSessionStatesAgreesWithList(t *testing.T) {
	handler, writer, sessionID := newSessionStateFixture(t)

	readList := func() sessionRow {
		recorder := httptest.NewRecorder()
		handler.HandleSessionList(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		var payload struct {
			Sessions []sessionRow `json:"sessions"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
		require.Len(t, payload.Sessions, 1)
		return payload.Sessions[0]
	}
	readStates := func() (sessionStateRow, int, string) {
		recorder := httptest.NewRecorder()
		handler.HandleSessionStates(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/states", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		var payload struct {
			Sessions      []sessionStateRow `json:"sessions"`
			ArchivedCount int               `json:"archived_count"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
		require.Len(t, payload.Sessions, 1)
		return payload.Sessions[0], payload.ArchivedCount, recorder.Body.String()
	}

	listRow := readList()
	stateRow, archived, body := readStates()
	require.Equal(t, sessionID, stateRow.ID)
	require.Equal(t, listRow.State, stateRow.State)
	require.Equal(t, listRow.Turns, stateRow.Turns)
	require.Equal(t, listRow.Tokens, stateRow.Tokens)
	require.Equal(t, 0, archived)
	require.NotContains(t, body, `"title"`, "the compact poll carries no title")

	// A new turn moves both answers to running together.
	_, err := writer.Append(context.Background(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_2",
		},
		Payload: map[string]any{
			"input": "第二问",
			"turn":  types.FlowTurn{ID: "ft_2", FlowSessionID: sessionID, Origin: "user", Input: "第二问"},
		},
	})
	require.NoError(t, err)

	listRow = readList()
	stateRow, _, _ = readStates()
	require.Equal(t, "running", listRow.State)
	require.Equal(t, listRow.State, stateRow.State)
	require.Equal(t, "初始标题", listRow.Title, "the list still carries the title the compact poll omits")
}

// The workspace stream sends a snapshot on connect and then only the rows that
// moved, so a drawn sidebar stops polling the list for state.
func TestSessionStreamSendsSnapshotThenChangedRows(t *testing.T) {
	handler, writer, sessionID := newSessionStateFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/stream", nil).WithContext(ctx)
	recorder := newSyncRecorder()

	done := make(chan struct{})
	go func() {
		handler.HandleSessionStream(recorder, request)
		close(done)
	}()

	readMessages := func() []sessionStreamMessage {
		var messages []sessionStreamMessage
		for _, frame := range strings.Split(recorder.String(), "\n\n") {
			for _, line := range strings.Split(frame, "\n") {
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				var message sessionStreamMessage
				if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &message); err != nil {
					continue
				}
				messages = append(messages, message)
			}
		}
		return messages
	}
	waitForMessage := func(want string, check func(sessionStreamMessage) bool) sessionStreamMessage {
		deadline := time.After(3 * time.Second)
		for {
			for _, message := range readMessages() {
				if message.Type == want && check(message) {
					return message
				}
			}
			select {
			case <-deadline:
				t.Fatalf("no %q frame matching the expectation; body=%s", want, recorder.String())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}

	snapshot := waitForMessage("snapshot", func(message sessionStreamMessage) bool {
		return len(message.Sessions) == 1
	})
	require.Equal(t, sessionID, snapshot.Sessions[0].ID)
	require.Equal(t, "done", snapshot.Sessions[0].State)
	require.NotNil(t, snapshot.ArchivedCount)
	require.Equal(t, 0, *snapshot.ArchivedCount)

	// A turn starting is what moves the row's state; the stream has to say so
	// without the client asking.
	_, err := writer.Append(context.Background(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_2",
		},
		Payload: map[string]any{
			"input": "第二问",
			"turn":  types.FlowTurn{ID: "ft_2", FlowSessionID: sessionID, Origin: "user", Input: "第二问"},
		},
	})
	require.NoError(t, err)

	update := waitForMessage("update", func(message sessionStreamMessage) bool {
		return len(message.Sessions) == 1 && message.Sessions[0].State == "running"
	})
	require.Equal(t, sessionID, update.Sessions[0].ID)
	require.Equal(t, 2, update.Sessions[0].Turns)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the workspace stream did not stop after the client went away")
	}
}

// Archiving writes a marker instead of appending an event; the workspace stream
// still has to tell another open page that the row left the active list.
func TestSessionStreamPushesArchiveChange(t *testing.T) {
	handler, _, sessionID := newSessionStateFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/stream", nil).WithContext(ctx)
	recorder := newSyncRecorder()
	done := make(chan struct{})
	go func() {
		handler.HandleSessionStream(recorder, request)
		close(done)
	}()
	waitFor := func(want string) {
		deadline := time.After(3 * time.Second)
		for !strings.Contains(recorder.String(), want) {
			select {
			case <-deadline:
				t.Fatalf("no %q frame; body=%s", want, recorder.String())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor(`"type":"snapshot"`)

	patch := httptest.NewRequest(http.MethodPatch, "/api/sessions/"+sessionID, strings.NewReader(`{"archived":true}`))
	patch.SetPathValue("id", sessionID)
	patchRecorder := httptest.NewRecorder()
	handler.HandlePatchSession(patchRecorder, patch)
	require.Equal(t, http.StatusOK, patchRecorder.Code, patchRecorder.Body.String())

	waitFor(`"archived":true`)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the workspace stream did not stop after the client went away")
	}
}

// A store without a workspace feed answers 501 so the page can fall back to
// polling instead of reconnecting forever against an endpoint it will never get.
func TestSessionStreamReportsUnsupportedStore(t *testing.T) {
	handler, _, _ := newSessionStateFixture(t)
	bare := NewHandler()
	bare.SetFileStore(handler.files)

	recorder := httptest.NewRecorder()
	bare.HandleSessionStream(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/stream", nil))
	require.Equal(t, http.StatusNotImplemented, recorder.Code)
}

// Archiving is the point a conversation stops producing work, so its temporary
// directory is removed with the compressed logs instead of staying on disk.
func TestSessionArchiveRemovesTmp(t *testing.T) {
	handler, _, sessionID := newSessionStateFixture(t)
	tmpFile := ".agents/data/sessions/" + sessionID + "/tmp/notes.txt"
	require.NoError(t, handler.files.Write(tmpFile, []byte("temp\n")))
	require.True(t, handler.files.Exists(tmpFile))

	patch := httptest.NewRequest(http.MethodPatch, "/api/sessions/"+sessionID, strings.NewReader(`{"archived":true}`))
	patch.SetPathValue("id", sessionID)
	recorder := httptest.NewRecorder()
	handler.HandlePatchSession(recorder, patch)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.False(t, handler.files.Exists(tmpFile))
}
