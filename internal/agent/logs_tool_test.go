package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const logsTestDay = "2026-03-04"

// logsFixture writes one day of log lines and returns a tool over them.
func logsFixture(t *testing.T) *LogsTool {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	lines := strings.Join([]string{
		`{"ts":"2026-03-04T10:00:00Z","level":"info","msg":"turn started","flow_session_id":"fs_test_session"}`,
		`{"ts":"2026-03-04T10:00:01Z","level":"debug","msg":"prompt built","flow_session_id":"fs_test_session"}`,
		`{"ts":"2026-03-04T10:00:02Z","level":"warn","msg":"model retry","flow_session_id":"fs_test_session","attempt":1}`,
		`{"ts":"2026-03-04T10:00:03Z","level":"error","msg":"tool failed","flow_session_id":"fs_test_session","error":"boom"}`,
		`{"ts":"2026-03-04T10:00:04Z","level":"error","msg":"tool failed","flow_session_id":"fs_other"}`,
		"not-json-line-at-all",
		"",
	}, "\n")
	require.NoError(t, files.Write(".agents/data/logs/"+logsTestDay+".log", []byte(lines)))
	return NewLogsTool(files)
}

func logsScopeCtx(sessionID string) context.Context {
	return types.WithToolScope(context.Background(), types.ToolScope{FlowSessionID: sessionID})
}

// The default read is what a diagnostic question needs: this conversation, warn
// and above, without the debug noise a workspace may have enabled.
func TestLogsToolDefaultsToThisSessionAtInfo(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{"date": logsTestDay})
	require.NoError(t, err)
	require.True(t, result.Success)

	require.Contains(t, result.Content, `"turn started"`)
	require.Contains(t, result.Content, `"model retry"`)
	require.NotContains(t, result.Content, `"prompt built"`, "debug lines are below the default level")

	// Another session's line must not appear: the tool reads the caller's session.
	require.NotContains(t, result.Content, "fs_other")
}

func TestLogsToolLevelAndContainsFilters(t *testing.T) {
	tool := logsFixture(t)

	errorsOnly, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "level": "error",
	})
	require.NoError(t, err)
	require.Contains(t, errorsOnly.Content, `"tool failed"`)
	require.NotContains(t, errorsOnly.Content, `"model retry"`)

	narrowed, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "contains": "RETRY",
	})
	require.NoError(t, err)
	require.Contains(t, narrowed.Content, `"model retry"`)
	require.NotContains(t, narrowed.Content, `"turn started"`)
	require.Contains(t, narrowed.Content, `"matched": 1`)
}

// scope=all is the periodic-review read: every session in this workspace.
func TestLogsToolScopeAllWidens(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "scope": "all", "level": "error",
	})

	require.NoError(t, err)
	require.Contains(t, result.Content, "fs_other")
	require.Contains(t, result.Content, `"fs_test_session"`)
}

// A partially written last line is still evidence: it is kept as raw text instead
// of being dropped, because that is the line a crash leaves behind.
func TestLogsToolKeepsUndecodableLines(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "scope": "all",
	})

	require.NoError(t, err)
	require.Contains(t, result.Content, "not-json-line-at-all")
}

func TestLogsToolLimitKeepsNewest(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "limit": 2,
	})

	require.NoError(t, err)
	require.Contains(t, result.Content, `"returned": 2`)
	require.Contains(t, result.Content, `"truncated": true`)
	require.Contains(t, result.Content, `"tool failed"`, "the newest lines survive the cut")
	require.NotContains(t, result.Content, `"turn started"`)
}

func TestLogsToolRefusesAnotherSession(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "session_id": "fs_elsewhere",
	})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "not fs_elsewhere")
}

// A day the engine never ran has no file; that is an empty read, not a failure.
func TestLogsToolMissingDayIsAnEmptyRead(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{"date": "2026-01-01"})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "no log for 2026-01-01")
}

func TestLogsToolRequiresASessionContext(t *testing.T) {
	tool := logsFixture(t)

	result, err := tool.Execute(context.Background(), map[string]any{})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "Flow session context")
}

func TestLogsToolDefaultsToToday(t *testing.T) {
	tool := logsFixture(t)
	today := time.Now().UTC().Format("2006-01-02")

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{})

	require.NoError(t, err)
	// The fixture wrote a fixed day, so "today" has no file: the point is that the
	// error names today rather than failing for another reason.
	require.Contains(t, result.Error, today)
}

// A span id is what turns a log from a pile of lines into "everything that happened
// inside this one call" — the join the trace endpoint and the log share.
func TestLogsToolFiltersBySpanID(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	lines := strings.Join([]string{
		`{"level":"info","msg":"model request usage","flow_session_id":"fs_test_session","span_id":"tt_a:answer:round:0"}`,
		`{"level":"warn","msg":"model call failed, retrying","flow_session_id":"fs_test_session","span_id":"tt_a:answer:round:0"}`,
		`{"level":"info","msg":"model request usage","flow_session_id":"fs_test_session","span_id":"tt_a:answer:round:1"}`,
	}, "\n")
	require.NoError(t, files.Write(".agents/data/logs/"+logsTestDay+".log", []byte(lines)))
	tool := NewLogsTool(files)

	result, err := tool.Execute(logsScopeCtx("fs_test_session"), map[string]any{
		"date": logsTestDay, "span_id": "tt_a:answer:round:0",
	})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"matched": 2`)
	require.Contains(t, result.Content, "model call failed, retrying")
	require.NotContains(t, result.Content, `"round:1"`)
}
