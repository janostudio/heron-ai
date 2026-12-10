package view

import (
	"fmt"
	"net/http"
	"path"
	"runtime/debug"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
)

// WithAccessLog wraps a handler with one log line per request and a panic
// boundary.
//
// It exists because the handlers deliberately log nothing: a refused request, a
// 404 or a 500 left no trace anywhere, so "the page said it failed at 10:03" could
// not be answered from a log at all — only a request that produced events could be
// reconstructed, and the failing ones are precisely the ones that produced none.
func WithAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		// A handler panic used to reach net/http, which prints a bare line to
		// stderr — outside the JSON log, without the request's identity and
		// without a stack. Recovering here keeps the process serving and puts
		// the stack where the rest of the diagnostics are.
		defer func() {
			if recovered := recover(); recovered != nil {
				logging.Error("http handler panicked", map[string]any{
					"method":          r.Method,
					"path":            pathOnly(r),
					"flow_session_id": sessionIDFromPath(r.URL.Path),
					"panic":           recoveredString(recovered),
					"stack":           string(debug.Stack()),
				})
				if !recorder.wrote {
					http.Error(recorder, "internal error", http.StatusInternalServerError)
					recorder.status = http.StatusInternalServerError
				}
			}
			logRequest(r, recorder, time.Since(started))
		}()

		next.ServeHTTP(recorder, r)
	})
}

// logRequest writes the access line. Level follows the outcome, so a failing
// endpoint is visible at the default level without turning every read into noise.
func logRequest(r *http.Request, recorder *statusRecorder, elapsed time.Duration) {
	fields := map[string]any{
		"method":      r.Method,
		"path":        pathOnly(r),
		"status":      recorder.status,
		"duration_ms": elapsed.Milliseconds(),
		"bytes":       recorder.bytes,
	}
	if sessionID := sessionIDFromPath(r.URL.Path); sessionID != "" {
		fields["flow_session_id"] = sessionID
	}
	switch {
	case recorder.status >= http.StatusInternalServerError:
		logging.Error("http request failed", fields)
	case recorder.status >= http.StatusBadRequest:
		logging.Warn("http request refused", fields)
	case quietPath(r.URL.Path):
		// Health probes and static assets repeat constantly; at info they would
		// bury the requests a person actually made.
		logging.Debug("http request", fields)
	default:
		logging.Info("http request", fields)
	}
}

// quietPath reports whether a path is polled rather than requested.
func quietPath(p string) bool {
	return p == "/api/health" || p == "/metrics" || strings.HasPrefix(p, "/static/")
}

// pathOnly drops the query string. It can carry a file path or a token, and no
// diagnostic question needs it: the route plus the outcome is the line.
func pathOnly(r *http.Request) string {
	if trimmed := path.Clean(r.URL.Path); trimmed != "" {
		return trimmed
	}
	return "/"
}

// sessionIDFromPath extracts the Flow session id the request addresses.
//
// It is read from the path only, never from the query: the query is not logged, so
// taking the id from there would make the field present in one line and absent in
// the next for the same session.
func sessionIDFromPath(p string) string {
	clean := path.Clean(p)
	if rest, ok := strings.CutPrefix(clean, "/s/"); ok {
		return strings.SplitN(rest, "/", 2)[0]
	}
	if rest, ok := strings.CutPrefix(clean, "/api/sessions/"); ok {
		id := strings.SplitN(rest, "/", 2)[0]
		if id == "turn" {
			return ""
		}
		return id
	}
	return ""
}

func recoveredString(recovered any) string {
	if err, ok := recovered.(error); ok {
		return err.Error()
	}
	return fmt.Sprintf("%v", recovered)
}

// statusRecorder keeps the status and byte count while leaving the rest of the
// ResponseWriter reachable: the event stream needs Flush, and a wrapper that
// swallowed it would turn every SSE response into a buffered one.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(data []byte) (int, error) {
	s.wrote = true
	written, err := s.ResponseWriter.Write(data)
	s.bytes += written
	return written, err
}

// Flush forwards to the underlying writer when it supports flushing.
func (s *statusRecorder) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap exposes the wrapped writer to http.ResponseController.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
