package view

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/heron-ai/heron-engine/internal/knowledge"
)

// HandleKnowledgeLearn serves POST /api/knowledge/learn with an optional
// {"session_id","model"} body. Omitting session_id runs one pass over every
// session. The call is synchronous: the response carries the per-session
// report the Knowledge tool returns.
func (h *Handler) HandleKnowledgeLearn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
		Model     string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeDecodeError(w, err)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID != "" && !sessionIDPattern.MatchString(sessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	result, err := h.knowledge.Learn(r.Context(), knowledge.LearnRequest{
		SessionID: sessionID,
		Model:     strings.TrimSpace(req.Model),
	})
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeGC serves POST /api/knowledge/gc: archive active entries whose
// expires_at has passed.
func (h *Handler) HandleKnowledgeGC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	result, err := h.knowledge.GC(r.Context())
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// writeKnowledgeError maps a digest failure to a status a client acts on: a
// run already in flight is a conflict, everything else is the server's.
func writeKnowledgeError(w http.ResponseWriter, err error) {
	if errors.Is(err, knowledge.ErrDigestBusy) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}
