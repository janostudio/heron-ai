package view

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
)

// HandleSessionSearch serves GET /api/sessions/search?q=&session_id=&limit=:
// full-text search over indexed chat events.
func (h *Handler) HandleSessionSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		http.Error(w, "q is required", http.StatusBadRequest)
		return
	}
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	result, err := sessionlist.SearchEvents(h.files, sessionlist.SessionsDir, query,
		strings.TrimSpace(r.URL.Query().Get("session_id")), limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, result)
}

// HandleSessionReindex serves POST /api/sessions/reindex: rebuild the derived
// session/event SQLite index from the JSONL logs.
func (h *Handler) HandleSessionReindex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	stats, err := sessionlist.ReindexSessions(h.files, sessionlist.SessionsDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, stats)
}
