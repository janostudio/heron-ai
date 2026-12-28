package view

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func newBlobTurnFixture(t *testing.T) (*Handler, *recordingFileStore, string) {
	t.Helper()
	store := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(store)
	const sessionID = "fs_blob_turn"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	body := strings.Repeat("blob-body-", 800)
	messages := []any{
		map[string]any{"role": "user", "content": body},
		map[string]any{"role": "assistant", "content": body + "-reply"},
	}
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
	turn := types.FlowTurn{ID: "ft_1", FlowSessionID: sessionID, Origin: "user", Input: "问"}
	appendEvent(types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "问", "turn": turn})
	appendEvent(types.EventAgentTurnCompleted, "ft_1", map[string]any{
		"call_result": map[string]any{
			"status": "completed",
			"reply":  "答",
			"checkpoint": map[string]any{
				"id": "ck_blob", "status": "waiting_input",
				"pending_input": map[string]any{"question": "q"},
				"messages":      messages,
			},
		},
	})
	appendEvent(types.EventFlowTurnEnded, "ft_1", map[string]any{"turn": turn, "origin": "user", "reply": "答"})

	records := newRecordingFileStore(store)
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, storage.NewJSONLSessionWriter(records), nil, nil)
	handler.SetFileStore(records)
	return handler, records, sessionID
}

func TestTurnEventsBlobOnDemand(t *testing.T) {
	handler, records, sessionID := newBlobTurnFixture(t)

	summary, code := readTurnEvents(t, handler, sessionID, "ft_1", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(summary), "messages_blob")
	require.NotContains(t, string(summary), "blob-body-blob-body")
	require.Zero(t, len(records.opens), "the summary page must not open a blob")

	full, code := readTurnEvents(t, handler, sessionID, "ft_1", "&fields=full")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(full), "blob-body-blob-body")

	blob, code := readTurnEvents(t, handler, sessionID, "ft_1", "&fields=blob")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(blob), "blob-body-blob-body")

	var fullView, blobView struct {
		Events []eventView `json:"events"`
	}
	require.NoError(t, json.Unmarshal(full, &fullView))
	require.NoError(t, json.Unmarshal(blob, &blobView))
	require.Equal(t, len(fullView.Events), len(blobView.Events))
	for i := range fullView.Events {
		require.Equal(t, fullView.Events[i].Payload, blobView.Events[i].Payload)
	}
	require.Positive(t, len(records.opens), "the on-demand read streams the blob")
}
