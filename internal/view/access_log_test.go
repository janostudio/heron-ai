package view

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/logging"
)

// captureLogger records every line the access middleware writes.
type captureLogger struct {
	mu    sync.Mutex
	lines []capturedLine
}

type capturedLine struct {
	Level  string
	Msg    string
	Fields map[string]any
}

func (c *captureLogger) record(level, msg string, fields map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, capturedLine{Level: level, Msg: msg, Fields: fields})
}

func (c *captureLogger) Debug(msg string, fields map[string]any) { c.record("debug", msg, fields) }
func (c *captureLogger) Info(msg string, fields map[string]any)  { c.record("info", msg, fields) }
func (c *captureLogger) Warn(msg string, fields map[string]any)  { c.record("warn", msg, fields) }
func (c *captureLogger) Error(msg string, fields map[string]any) { c.record("error", msg, fields) }

func (c *captureLogger) only(t *testing.T) capturedLine {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Len(t, c.lines, 1, "expected exactly one log line")
	return c.lines[0]
}

func withCapture(t *testing.T) *captureLogger {
	t.Helper()
	logger := &captureLogger{}
	logging.SetDefault(logger)
	t.Cleanup(func() { logging.SetDefault(nil) })
	return logger
}

// A successful request has to leave one line that says which request it was and
// how long it took: without it, "the page was slow at 10:03" is unanswerable.
func TestAccessLogRecordsSuccessfulRequest(t *testing.T) {
	logger := withCapture(t)
	handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/config", nil))

	line := logger.only(t)
	require.Equal(t, "info", line.Level)
	require.Equal(t, "http request", line.Msg)
	require.Equal(t, http.MethodGet, line.Fields["method"])
	require.Equal(t, "/api/config", line.Fields["path"])
	require.Equal(t, http.StatusOK, line.Fields["status"])
	require.Equal(t, 2, line.Fields["bytes"])
	require.GreaterOrEqual(t, line.Fields["duration_ms"], int64(1))
}

// A refused or failed request is what a reader goes looking for, so it must not be
// recorded at the same level as a successful poll.
func TestAccessLogLevelFollowsOutcome(t *testing.T) {
	cases := []struct {
		name   string
		status int
		level  string
		msg    string
	}{
		{name: "client error", status: http.StatusBadRequest, level: "warn", msg: "http request refused"},
		{name: "server error", status: http.StatusInternalServerError, level: "error", msg: "http request failed"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			logger := withCapture(t)
			handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
			}))

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/sessions", nil))

			line := logger.only(t)
			require.Equal(t, test.level, line.Level)
			require.Equal(t, test.msg, line.Msg)
			require.Equal(t, test.status, line.Fields["status"])
		})
	}
}

// Health probes repeat several times a minute; at info they would bury the
// requests a person actually made.
func TestAccessLogQuietsHealthAndStatic(t *testing.T) {
	for _, path := range []string{"/api/health", "/static/app.js"} {
		t.Run(path, func(t *testing.T) {
			logger := withCapture(t)
			handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))

			require.Equal(t, "debug", logger.only(t).Level)
		})
	}
}

// The query string is not logged: it can carry a token or a file path, and the
// route plus the outcome is the diagnostic line.
func TestAccessLogDropsQueryString(t *testing.T) {
	logger := withCapture(t)
	handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	handler.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/api/config?token=secret&files=/etc/passwd", nil))

	line := logger.only(t)
	require.Equal(t, "/api/config", line.Fields["path"])
	require.NotContains(t, line.Fields, "query")
}

// The session id is what makes a line joinable to the event stream; it is read
// from the path for the two shapes that carry one.
func TestAccessLogRecordsSessionFromPath(t *testing.T) {
	cases := map[string]string{
		"/s/fs_test_session":                   "fs_test_session",
		"/api/sessions/fs_test_session/turns":  "fs_test_session",
		"/api/sessions/fs_test_session/status": "fs_test_session",
		"/api/sessions":                        "",
	}
	for path, want := range cases {
		t.Run(path, func(t *testing.T) {
			logger := withCapture(t)
			handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))

			line := logger.only(t)
			got, ok := line.Fields["flow_session_id"]
			if want == "" {
				require.False(t, ok, "no session field for a path without one")
				return
			}
			require.Equal(t, want, got)
		})
	}
}

// A panic used to reach net/http, which prints a bare line outside the JSON log.
// The middleware must keep serving, answer 500 and record the stack.
func TestAccessLogRecoversPanic(t *testing.T) {
	logger := withCapture(t)
	handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))

	recorder := httptest.NewRecorder()
	require.NotPanics(t, func() {
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/sessions", nil))
	})

	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	logger.mu.Lock()
	lines := append([]capturedLine(nil), logger.lines...)
	logger.mu.Unlock()
	require.Len(t, lines, 2, "one line for the panic, one for the request")
	require.Equal(t, "error", lines[0].Level)
	require.Equal(t, "http handler panicked", lines[0].Msg)
	require.Equal(t, "boom", lines[0].Fields["panic"])
	require.Contains(t, lines[0].Fields["stack"], "access_log_test.go", "the stack must locate the panic")
	require.Equal(t, http.StatusInternalServerError, lines[1].Fields["status"])
}

// The event stream needs Flush; a wrapper that swallowed it would turn every SSE
// response into a buffered one.
func TestAccessLogKeepsFlusher(t *testing.T) {
	withCapture(t)
	flushed := false
	handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		require.True(t, ok, "the wrapped writer must still flush")
		_, _ = w.Write([]byte("event\n"))
		flusher.Flush()
		flushed = true
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/sessions/fs_test_session/stream", nil))

	require.True(t, flushed)
}

// A handler that never sets a status is a 200, not a zero.
func TestAccessLogDefaultsToOK(t *testing.T) {
	logger := withCapture(t)
	handler := WithAccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	require.Equal(t, http.StatusOK, logger.only(t).Fields["status"])
}
