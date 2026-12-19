package view

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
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

// HandleKnowledgeList serves GET /api/knowledge: entry metadata filtered by
// q/query, scope, kind, status and limit. Bodies are not returned.
func (h *Handler) HandleKnowledgeList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	text := strings.TrimSpace(query.Get("q"))
	if text == "" {
		text = strings.TrimSpace(query.Get("query"))
	}
	limit := 0
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	result, err := h.knowledge.List(r.Context(), knowledge.ListRequest{
		Scope:  strings.TrimSpace(query.Get("scope")),
		Kind:   strings.TrimSpace(query.Get("kind")),
		Topic:  strings.TrimSpace(query.Get("topic")),
		Tag:    strings.TrimSpace(query.Get("tag")),
		Query:  text,
		Status: strings.TrimSpace(query.Get("status")),
		Limit:  limit,
	})
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown status") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeCurate serves POST /api/knowledge/curate with an optional
// {"scope","kind","model","apply"} body: a cleanup plan, applied only when
// apply is true.
func (h *Handler) HandleKnowledgeCurate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Scope string `json:"scope"`
		Kind  string `json:"kind"`
		Topic string `json:"topic"`
		Tag   string `json:"tag"`
		Model string `json:"model"`
		Apply bool   `json:"apply"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeDecodeError(w, err)
		return
	}
	result, err := h.knowledge.Curate(r.Context(), knowledge.CurateRequest{
		Scope: strings.TrimSpace(req.Scope),
		Kind:  strings.TrimSpace(req.Kind),
		Topic: strings.TrimSpace(req.Topic),
		Tag:   strings.TrimSpace(req.Tag),
		Model: strings.TrimSpace(req.Model),
		Apply: req.Apply,
	})
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeRead serves GET /api/knowledge/pages/{id}: one page with
// transclusions expanded plus its links and backlinks.
func (h *Handler) HandleKnowledgeRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing page id", http.StatusBadRequest)
		return
	}
	result, err := h.knowledge.ReadPage(r.Context(), id)
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgePageLinks serves GET /api/knowledge/pages/{id}/links.
func (h *Handler) HandleKnowledgePageLinks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing page id", http.StatusBadRequest)
		return
	}
	result, err := h.knowledge.Links(r.Context(), id)
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeGraph serves GET /api/knowledge/graph with optional
// scope/kind/topic/tag/limit filters.
func (h *Handler) HandleKnowledgeGraph(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	limit := 0
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	result, err := h.knowledge.Graph(r.Context(), knowledge.GraphRequest{
		Scope: strings.TrimSpace(query.Get("scope")),
		Kind:  strings.TrimSpace(query.Get("kind")),
		Topic: strings.TrimSpace(query.Get("topic")),
		Tag:   strings.TrimSpace(query.Get("tag")),
		Limit: limit,
	})
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeTags serves GET /api/knowledge/tags.
func (h *Handler) HandleKnowledgeTags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	result, err := h.knowledge.Tags(r.Context())
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleKnowledgeReindex serves POST /api/knowledge/reindex: rebuild the
// derived search/link index from the Markdown files.
func (h *Handler) HandleKnowledgeReindex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.knowledge == nil {
		http.Error(w, "knowledge digest is not configured", http.StatusServiceUnavailable)
		return
	}
	result, err := h.knowledge.Reindex(r.Context())
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	writeJSON(w, result)
}

// writeKnowledgeError maps a digest failure to a status a client acts on: a
// run already in flight is a conflict, everything else is the server's.
func writeKnowledgeError(w http.ResponseWriter, err error) {
	if errors.Is(err, knowledge.ErrPageNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if errors.Is(err, knowledge.ErrDigestBusy) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}
