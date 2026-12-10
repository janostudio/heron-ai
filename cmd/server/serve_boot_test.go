package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/logging"
)

// A startup failure has to reach the log file, because the process is gone by the
// time anyone looks: one line on stderr is not a record.
func TestBootstrapLoggerWritesStartupFailureToTheLog(t *testing.T) {
	workspace := t.TempDir()
	t.Chdir(workspace)

	logger := installBootstrapLogger("")
	defer func() { _ = logger.Close() }()

	fields := serveFailureFields("build-runtime", map[string]any{
		"flow": ".agents/flows/default.yml",
	}, os.ErrNotExist)
	require.Equal(t, "build-runtime", fields["reason"])
	require.Equal(t, ".agents/flows/default.yml", fields["flow"])
	require.Contains(t, fields["error"], "file does not exist")

	// The payload is what failServe hands to the logger; write it the same way and
	// read it back the way an operator would.
	logging.Error("serve: failed to start", fields)
	_ = logger.Close()

	line := requireSingleLogLine(t, workspace)
	require.Equal(t, "error", line["level"])
	require.Equal(t, "serve: failed to start", line["msg"])
	require.Equal(t, "build-runtime", line["reason"])
	require.Equal(t, ".agents/flows/default.yml", line["flow"])
}

// The refusal case keeps the operator hint in the log: it is the line a restarted
// service is diagnosed from, and "refused" without "why" costs a round trip.
func TestServeFailureFieldsKeepTheHint(t *testing.T) {
	fields := serveFailureFields("refused-exposure", map[string]any{
		"host": "0.0.0.0",
		"hint": "pass --auth-token",
	}, os.ErrPermission)

	require.Equal(t, "refused-exposure", fields["reason"])
	require.Equal(t, "0.0.0.0", fields["host"])
	require.Equal(t, "pass --auth-token", fields["hint"])
}

// nil is a valid failure reason (a missing flag), so the payload must not carry an
// "error": "" that reads like a message was lost.
func TestServeFailureFieldsOmitNilError(t *testing.T) {
	fields := serveFailureFields("no-flow", nil, nil)

	require.Equal(t, "no-flow", fields["reason"])
	require.NotContains(t, fields, "error")
}

// requireSingleLogLine reads the one line the logger wrote and returns it decoded.
func requireSingleLogLine(t *testing.T, workspace string) map[string]any {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workspace, ".agents", "data", "logs"))
	require.NoError(t, err, "the log directory must exist after a failure line was written")
	require.Len(t, entries, 1)

	data, err := os.ReadFile(filepath.Join(workspace, ".agents", "data", "logs", entries[0].Name()))
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 1, "exactly one failure line for one failed start")

	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &decoded))
	return decoded
}
