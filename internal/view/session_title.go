package view

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// maxSessionTitleRunes bounds a name. Long enough for a sentence that says what
// the conversation is about, short enough that the sidebar row still shows it.
const maxSessionTitleRunes = 120

// HandleSessionTitle renames a conversation.
//
// The name is an event, not a sidecar field: sessions are event streams, and a
// title that lives outside them would be invisible to replay, to the list, and
// to anyone reading the file. Appending session.updated keeps the rename in the
// same history as everything else the session did.
func (h *Handler) HandleSessionTitle(w http.ResponseWriter, r *http.Request) {
	if h.sessions == nil {
		http.Error(w, "sessions are not writable in this process", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		http.Error(w, "session_id is required", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(req.Title)
	if utf8.RuneCountInString(title) > maxSessionTitleRunes {
		http.Error(w, "title is longer than 120 characters", http.StatusBadRequest)
		return
	}

	replay, err := h.sessions.Replay(r.Context(), sessionID)
	if err != nil || replay == nil || len(replay.Events) == 0 {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	// The rename carries the session forward rather than replacing it: the readers
	// of this event take the fields it sets and keep the rest.
	now := time.Now().UTC()
	session := types.FlowSession{ID: sessionID, Title: title, UpdatedAt: now}
	for _, event := range replay.Events {
		if event.Type != types.EventFlowSessionCreated && event.Type != types.EventFlowSessionUpdated {
			continue
		}
		record, _ := event.Payload["session"].(map[string]any)
		if record == nil {
			continue
		}
		if flowID, _ := record["flow_id"].(string); flowID != "" {
			session.FlowID = flowID
		}
		if status, _ := record["status"].(string); status != "" {
			session.Status = types.SessionStatus(status)
		}
		if created, _ := record["created_at"].(string); created != "" {
			if at, err := time.Parse(time.RFC3339Nano, created); err == nil {
				session.CreatedAt = at
			}
		}
	}

	if _, err := h.sessions.Append(r.Context(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionUpdated,
			FlowSessionID: sessionID,
		},
		Payload: map[string]any{"session": session},
	}); err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}

	writeJSON(w, map[string]any{"updated": true, "session_id": sessionID, "title": title})
}
