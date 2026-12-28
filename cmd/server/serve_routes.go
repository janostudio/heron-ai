package main

import (
	"fmt"
	"net/http"
	"strings"
)

// routeMethods declares what each API path with a fixed URL answers.
//
// Why a table instead of the mux's own method patterns: the static handler is
// registered on "/" and therefore matches every path, so an unmatched method
// would fall through to it and answer 404 from the embedded FS instead of
// saying the method is wrong. Guarding before the mux keeps 405 honest and
// keeps `Allow` accurate.
//
// A path absent from the tables is passed through untouched: static assets,
// the viewer shell, and the handlers the mux registers with its own method
// patterns.
var routeMethods = map[string][]string{
	// GET reads the session index, POST starts a new session.
	"/api/sessions": {http.MethodGet, http.MethodPost},

	// Row state for a list that is already drawn: a compact poll and the
	// workspace event stream. Reads only.
	"/api/sessions/states": {http.MethodGet},
	"/api/sessions/stream": {http.MethodGet},
	"/api/sessions/search": {http.MethodGet},
	// Deleting and rebuilding the derived session/event index is a state
	// change, so it answers POST only. Both the search and the reindex route
	// carry the same segment count as /api/sessions/{id}: absent here, the
	// {id} pattern claims them and the guard answers PATCH only.
	"/api/sessions/reindex": {http.MethodPost},

	// Switching the workspace default model writes models.json, so it is a
	// state change and answers PUT only.
	"/api/models/default": {http.MethodPut},

	// A report publishes something outside this process, so it is a state
	// change and answers POST only.
	"/api/feedback": {http.MethodPost},

	// Read-only views.
	"/api/health": {http.MethodGet},
	"/api/media":  {http.MethodGet},

	// Cron schedules: GET reads the table, POST creates one definition.
	"/api/crons":         {http.MethodGet, http.MethodPost},
	"/api/crons/preview": {http.MethodPost},
}

// routePattern is one URL shape that carries an id in the path.
type routePattern struct {
	pattern string
	methods []string
}

// routePatterns declares the methods of every path with a variable segment.
// State changes (turns, cancel, approvals, resume, recovery, recall, model
// switches, archive/title edits) are POST, PUT or PATCH only: a GET that
// reached them would be a read request with a write effect.
var routePatterns = []routePattern{
	{"/api/sessions/{id}", []string{http.MethodPatch}},
	{"/api/sessions/{id}/turns", []string{http.MethodPost}},
	{"/api/sessions/{id}/record", []string{http.MethodGet}},
	{"/api/sessions/{id}/head", []string{http.MethodGet}},
	{"/api/sessions/{id}/nodes", []string{http.MethodGet}},
	{"/api/sessions/{id}/turns/{turn_id}/events", []string{http.MethodGet}},
	{"/api/sessions/{id}/trace", []string{http.MethodGet}},
	{"/api/sessions/{id}/status", []string{http.MethodGet}},
	{"/api/sessions/{id}/state", []string{http.MethodGet}},
	{"/api/sessions/{id}/stream", []string{http.MethodGet}},
	{"/api/sessions/{id}/topology", []string{http.MethodGet}},
	{"/api/sessions/{id}/resume", []string{http.MethodPost}},
	{"/api/sessions/{id}/approvals", []string{http.MethodPost}},
	{"/api/sessions/{id}/cancel", []string{http.MethodPost}},
	{"/api/sessions/{id}/recall", []string{http.MethodPost}},
	{"/api/sessions/{id}/recovery", []string{http.MethodGet, http.MethodPost}},
	{"/api/tool-tasks/{task_id}", []string{http.MethodGet}},
	{"/api/tool-tasks/{task_id}/cancel", []string{http.MethodPost}},
	{"/api/tool-tasks/{task_id}/stream", []string{http.MethodGet}},
	{"/api/agents/{id}/model", []string{http.MethodPut}},
	{"/api/crons/{id}", []string{http.MethodPatch}},
}

// allowedMethods reports the methods a path declares, and whether the path is
// declared at all.
func allowedMethods(path string) ([]string, bool) {
	if methods, ok := routeMethods[path]; ok {
		return methods, true
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for _, route := range routePatterns {
		if patternMatches(route.pattern, segments) {
			return route.methods, true
		}
	}
	return nil, false
}

// patternMatches reports whether the request segments fit one declared shape.
// A segment written as {name} stands for exactly one non-empty segment.
func patternMatches(pattern string, segments []string) bool {
	parts := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(parts) != len(segments) {
		return false
	}
	for i, part := range parts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			if segments[i] == "" {
				return false
			}
			continue
		}
		if part != segments[i] {
			return false
		}
	}
	return true
}

// withMethodGuard rejects a request whose method the path does not declare.
//
// Answering such a request by running the handler is how a "read" turns into a
// write: GET /api/sessions/fs_x/cancel is a perfectly valid path for the mux,
// and reaching the handler cancels. The guard is the only place that knows the
// difference between "this path exists" and "this path does this for this
// method".
func withMethodGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, ok := allowedMethods(r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		for _, method := range allowed {
			if r.Method == method {
				next.ServeHTTP(w, r)
				return
			}
		}
		// HEAD is implicit for a GET route: clients probe with it and expect the
		// headers, not a 405.
		if r.Method == http.MethodHead {
			for _, method := range allowed {
				if method == http.MethodGet {
					next.ServeHTTP(w, r)
					return
				}
			}
		}
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(w, "method "+r.Method+" is not allowed for "+r.URL.Path, http.StatusMethodNotAllowed)
	})
}

// maxRequestBodyBytes caps how much of one request body the server will buffer.
//
// Attachments are inlined base64 in the JSON body, so the cap has to fit a few
// files (base64 costs about a third more than the raw bytes) while staying far
// below the point where one client can make the engine allocate without bound.
// 32 MiB holds roughly 24 MiB of decoded attachments.
const maxRequestBodyBytes = 32 << 20

// withBodyLimit refuses an oversized body before a handler buffers it.
//
// The up-front check uses Content-Length, which a chunked request does not send.
// MaxBytesReader is installed for that case: it fails the read instead, and the
// handler turns *http.MaxBytesError into 413 (see view.writeDecodeError). A
// decode error alone would be reported as 400, which tells the client its JSON
// was malformed when the real answer is "send less".
func withBodyLimit(limit int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.ContentLength > limit {
			http.Error(w,
				fmt.Sprintf("request body is %d bytes; the limit is %d", r.ContentLength, limit),
				http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}
