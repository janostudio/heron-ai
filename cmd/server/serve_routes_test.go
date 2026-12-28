package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWithMethodGuard covers the gate that keeps a read request from having a
// write effect: every mutating path answers POST only, and a wrong method gets
// 405 with the methods it does answer.
func TestWithMethodGuard(t *testing.T) {
	reached := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	})
	guard := withMethodGuard(next)

	t.Run("wrong method is refused with Allow", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/fs_x/cancel", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want POST", allow)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times; a refused method must not reach it", reached)
		}
	})

	t.Run("declared method passes through", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/fs_x/cancel", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("session patch is the only method on the session itself", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/fs_x", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodPatch {
			t.Fatalf("Allow = %q, want PATCH", allow)
		}
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPatch, "/api/sessions/fs_x", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("a turn is posted, never read", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/fs_x/turns", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want POST", allow)
		}
	})

	t.Run("tool task cancel is posted", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/tool-tasks/task_1/cancel", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
	})

	t.Run("agent model switch is put", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/agents/writer/model", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
	})

	// The index's own two routes share the segment count of /api/sessions/{id},
	// so the pattern used to claim them and answer PATCH only: search and
	// reindex were unreachable over HTTP.
	t.Run("session search is read only", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/search", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
		reached = 0
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/search", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("Allow = %q, want GET", allow)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times; a refused method must not reach it", reached)
		}
	})

	t.Run("session reindex is posted", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/reindex", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
		reached = 0
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/reindex", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want POST", allow)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times; a refused method must not reach it", reached)
		}
	})

	t.Run("unlisted path passes through", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/static/app.js", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("session record is read only", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/fs_x/record", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times", reached)
		}
	})

	// The first screen is read only too; a POST is refused with Allow: GET
	// instead of falling through to the static handler's 404.
	t.Run("session head is read only", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/fs_x/head", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("Allow = %q, want GET", allow)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times", reached)
		}
		reached = 0
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/fs_x/head", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("session search is read only", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/search", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("Allow = %q, want GET", allow)
		}
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/search?q=x", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("session reindex is posted", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/sessions/reindex", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if allow := rr.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want POST", allow)
		}
		rr = httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/reindex", nil))
		if rr.Code != http.StatusOK || reached != 1 {
			t.Fatalf("status = %d reached = %d, want 200/1", rr.Code, reached)
		}
	})

	t.Run("one turn's events are read only", func(t *testing.T) {
		reached = 0
		rr := httptest.NewRecorder()
		guard.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions/fs_x/turns/ft_1/events", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
		}
		if reached != 0 {
			t.Fatalf("handler ran %d times", reached)
		}
	})
}

// TestWithBodyLimit covers the cap that keeps one request from making the engine
// buffer without bound. The up-front Content-Length check answers 413 before a
// handler allocates; the chunked path has no length to check and is enforced on
// read instead.
func TestWithBodyLimit(t *testing.T) {
	const limit = 1024

	t.Run("oversized Content-Length is refused before the handler", func(t *testing.T) {
		called := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		})
		h := withBodyLimit(limit, next)
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(strings.Repeat("x", limit*2)))
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusRequestEntityTooLarge)
		}
		if called {
			t.Fatal("handler ran on a body that was already refused")
		}
	})

	t.Run("read fails past the limit when no length is sent", func(t *testing.T) {
		var readErr error
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, readErr = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		})
		h := withBodyLimit(limit, next)
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(strings.Repeat("x", limit*2)))
		req.ContentLength = -1 // chunked: nothing to check up front
		h.ServeHTTP(rr, req)
		if readErr == nil {
			t.Fatal("read succeeded past the limit")
		}
	})

	t.Run("a body inside the limit passes through unchanged", func(t *testing.T) {
		var got string
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			got = string(data)
			w.WriteHeader(http.StatusOK)
		})
		h := withBodyLimit(limit, next)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader("small")))
		if rr.Code != http.StatusOK || got != "small" {
			t.Fatalf("status = %d body = %q, want 200/small", rr.Code, got)
		}
	})
}
