package tool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// newTestWorkspace builds a local workspace rooted at dir for tool tests.
func newTestWorkspace(t *testing.T, dir string) workspace.Workspace {
	t.Helper()
	ws, err := workspace.NewLocal(dir)
	require.NoError(t, err)
	return ws
}

// mockTool implements types.Tool for testing
type mockTool struct {
	name          string
	description   string
	params        map[string]any
	needsApproval bool
	executeFn     func(ctx context.Context, params map[string]any) (*types.ToolResult, error)
}

func (m *mockTool) Name() string               { return m.name }
func (m *mockTool) Description() string        { return m.description }
func (m *mockTool) Parameters() map[string]any { return m.params }
func (m *mockTool) NeedsApproval() bool        { return m.needsApproval }
func (m *mockTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	return m.executeFn(ctx, params)
}

func TestToolRegistry_RegisterAndLookup(t *testing.T) {
	reg := NewToolRegistry()
	tool := &mockTool{name: "test", description: "a test tool"}

	reg.Register(tool)

	found, err := reg.Lookup("test")
	require.NoError(t, err)
	assert.Equal(t, "test", found.Name())

	_, err = reg.Lookup("nonexistent")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestToolRegistry_List(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(&mockTool{name: "tool1"})
	reg.Register(&mockTool{name: "tool2"})

	tools := reg.List()
	assert.Len(t, tools, 2)
}

func TestToolRegistry_ListNames(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(&mockTool{name: "tool1"})
	reg.Register(&mockTool{name: "tool2"})

	names := reg.ListNames()
	assert.Len(t, names, 2)
	assert.Contains(t, names, "tool1")
	assert.Contains(t, names, "tool2")
}

func TestToolExecutor_Execute_Success(t *testing.T) {
	reg := NewToolRegistry()
	tool := &mockTool{
		name: "echo",
		executeFn: func(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
			msg, _ := params["message"].(string)
			return &types.ToolResult{Success: true, Content: msg}, nil
		},
	}
	reg.Register(tool)

	exec := NewToolExecutor(reg)
	result, err := exec.Execute(context.Background(), "echo", map[string]any{"message": "hello"})
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Equal(t, "hello", result.Content)
}

func TestToolExecutor_Execute_NotFound(t *testing.T) {
	reg := NewToolRegistry()
	exec := NewToolExecutor(reg)

	result, err := exec.Execute(context.Background(), "nonexistent", nil)
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Error, "not found")
}

func TestToolExecutor_ExecuteValidatesParameters(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(&mockTool{
		name: "typed",
		params: map[string]any{
			"message": map[string]any{
				"type":     "string",
				"required": true,
			},
		},
		executeFn: func(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
			return &types.ToolResult{Success: true}, nil
		},
	})
	exec := NewToolExecutor(reg)

	result, err := exec.Execute(context.Background(), "typed", map[string]any{})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `parameter "message" is required`)

	result, err = exec.Execute(context.Background(), "typed", map[string]any{"message": 1})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `parameter "message" must be a string`)

	result, err = exec.Execute(context.Background(), "typed", map[string]any{"message": "ok", "extra": true})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `unexpected parameter "extra"`)
}

func TestToolExecutor_ExecuteWithApproval_Approved(t *testing.T) {
	reg := NewToolRegistry()
	tool := &mockTool{
		name:          "safe",
		needsApproval: false,
		executeFn: func(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
			return &types.ToolResult{Success: true, Content: "ok"}, nil
		},
	}
	reg.Register(tool)

	exec := NewToolExecutor(reg)
	result, err := exec.ExecuteWithApproval(context.Background(), "safe", nil)
	require.NoError(t, err)
	assert.True(t, result.Success)
}

func TestToolExecutor_ExecuteWithApproval_NeedsApproval(t *testing.T) {
	reg := NewToolRegistry()
	tool := &mockTool{
		name:          "dangerous",
		needsApproval: true,
	}
	reg.Register(tool)

	exec := NewToolExecutor(reg)
	result, err := exec.ExecuteWithApproval(context.Background(), "dangerous", nil)
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Error, "requires approval")
}

func TestGenerateSchema(t *testing.T) {
	tool := &mockTool{
		name: "test",
		params: map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to file",
			},
		},
	}

	schema := GenerateSchema(tool)
	assert.Equal(t, "object", schema.Type)
	assert.Contains(t, schema.Properties, "file")
	assert.Equal(t, "string", schema.Properties["file"].Type)
	assert.Equal(t, "Path to file", schema.Properties["file"].Description)
}

func TestGenerateSchemaEdgeCases(t *testing.T) {
	tool := &mockTool{
		name: "test",
		params: map[string]any{
			"mode": map[string]any{
				"type":     "string",
				"required": true,
				"enum":     []string{"create", "replace", "edit"},
			},
			"max": map[string]any{
				"type": "integer",
			},
			"not_a_map": "ignored",
			"no_type":   map[string]any{"description": "desc only"},
		},
	}

	schema := GenerateSchema(tool)
	require.Equal(t, "object", schema.Type)

	require.Contains(t, schema.Properties, "mode")
	require.Equal(t, []string{"create", "replace", "edit"}, schema.Properties["mode"].Enum)
	require.Equal(t, []string{"mode"}, schema.Required)

	require.Contains(t, schema.Properties, "max")
	require.Equal(t, "integer", schema.Properties["max"].Type)

	require.Contains(t, schema.Properties, "no_type")
	require.Equal(t, "desc only", schema.Properties["no_type"].Description)
	require.Equal(t, "", schema.Properties["no_type"].Type)

	require.NotContains(t, schema.Properties, "not_a_map")
}

func TestGenerateSchemaEmptyParams(t *testing.T) {
	tool := &mockTool{name: "empty", params: map[string]any{}}
	schema := GenerateSchema(tool)
	require.Equal(t, "object", schema.Type)
	require.Empty(t, schema.Properties)
	require.Empty(t, schema.Required)
}

func TestGenerateSchemas(t *testing.T) {
	tools := []types.Tool{
		&mockTool{name: "t1", params: map[string]any{}},
		&mockTool{name: "t2", params: map[string]any{}},
	}

	schemas := GenerateSchemas(tools)
	assert.Len(t, schemas, 2)
}

func TestReadTool(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "test.txt")
	err := os.WriteFile(filename, []byte("hello world"), 0644)
	require.NoError(t, err)

	tool := NewReadTool(newTestWorkspace(t, dir))
	result, err := tool.Execute(context.Background(), map[string]any{"file": "test.txt"})
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Equal(t, "hello world", result.Content)

	// Test missing file
	result, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Error, "required")

	// Test file not found
	result, err = tool.Execute(context.Background(), map[string]any{"file": "nonexistent.txt"})
	require.NoError(t, err)
	assert.False(t, result.Success)
}

func TestReadToolCapsLargeFileByDefault(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("line of text\n", 3000)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "large.txt"), []byte(body), 0644))
	tool := NewReadTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{"file": "large.txt"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, true, result.Metadata["truncated"])
	assert.Contains(t, result.Content, "file truncated")
	assert.Contains(t, result.Content, "line_start/line_end")
	assert.Less(t, len(result.Content), len(body))

	explicit, err := tool.Execute(context.Background(), map[string]any{"file": "large.txt", "max_bytes": 20000})
	require.NoError(t, err)
	require.True(t, explicit.Success)
	assert.Greater(t, len(explicit.Content), 16384)
}

func TestReadToolSupportsLineRangeByteLimitAndRevision(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("one\ntwo\nthree\nfour\n"), 0644))
	tool := NewReadTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"file":       "fixture.txt",
		"line_start": 2,
		"line_end":   3,
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Equal(t, "two\nthree\n", result.Content)
	assert.Equal(t, 2, result.Metadata["line_start"])
	assert.Equal(t, 3, result.Metadata["line_end"])
	assert.NotEmpty(t, result.Metadata["revision"])
	assert.Equal(t, false, result.Metadata["truncated"])

	result, err = tool.Execute(context.Background(), map[string]any{
		"file":      "fixture.txt",
		"max_bytes": 5,
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.True(t, result.Metadata["truncated"].(bool))
	assert.LessOrEqual(t, len(result.Content), 5)
}

func TestWriteTool(t *testing.T) {
	dir := t.TempDir()
	tool := NewWriteTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"file":    "subdir/output.txt",
		"content": "test content",
	})
	require.NoError(t, err)
	assert.True(t, result.Success)

	data, err := os.ReadFile(filepath.Join(dir, "subdir/output.txt"))
	require.NoError(t, err)
	assert.Equal(t, "test content", string(data))

	// Test missing file
	result, err = tool.Execute(context.Background(), map[string]any{"content": "x"})
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Error, "required")
}

func TestReadWriteQueryWorkflowOnProjectFixture(t *testing.T) {
	dir := copyDirectoryForTest(t, filepath.Join("..", "..", "examples", "simple-qa", "project"))
	readTool := NewReadTool(newTestWorkspace(t, dir))
	writeTool := NewWriteTool(newTestWorkspace(t, dir))
	grepTool := NewGrepTool(newTestWorkspace(t, dir))
	globTool := NewGlobTool(newTestWorkspace(t, dir))

	config, err := readTool.Execute(context.Background(), map[string]any{"file": "src/config.js"})
	require.NoError(t, err)
	require.True(t, config.Success, config.Error)
	assert.Contains(t, config.Content, "port: 3000")
	revision := config.Metadata["revision"].(string)

	search, err := grepTool.Execute(context.Background(), map[string]any{
		"pattern": "greeting",
		"path":    "src",
		"include": "*.js",
	})
	require.NoError(t, err)
	require.True(t, search.Success, search.Error)
	assert.Contains(t, search.Content, "src/config.js")
	assert.Contains(t, search.Content, "src/greeting.js")

	files, err := globTool.Execute(context.Background(), map[string]any{
		"pattern": "**/*.js",
	})
	require.NoError(t, err)
	require.True(t, files.Success, files.Error)
	assert.Contains(t, files.Content, "src/config.js")
	assert.Contains(t, files.Content, "src/greeting.test.js")

	updated, err := writeTool.Execute(context.Background(), map[string]any{
		"file":          "src/config.js",
		"mode":          "edit",
		"old_text":      "port: 3000",
		"new_text":      "port: 4173",
		"base_revision": revision,
	})
	require.NoError(t, err)
	require.True(t, updated.Success, updated.Error)
	assert.Equal(t, "edit", updated.Metadata["mode"])
	assert.Equal(t, 1, updated.Metadata["matched_count"])

	verified, err := readTool.Execute(context.Background(), map[string]any{"file": "src/config.js"})
	require.NoError(t, err)
	require.True(t, verified.Success)
	assert.Contains(t, verified.Content, "port: 4173")
	assert.NotEqual(t, revision, verified.Metadata["revision"])

	// Restore the fixture so the test never modifies a checked-in example.
	_, err = writeTool.Execute(context.Background(), map[string]any{
		"file":          "src/config.js",
		"mode":          "edit",
		"old_text":      "port: 4173",
		"new_text":      "port: 3000",
		"base_revision": verified.Metadata["revision"],
	})
	require.NoError(t, err)
}

func copyDirectoryForTest(t *testing.T, source string) string {
	t.Helper()
	destination := t.TempDir()
	err := filepath.Walk(source, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	require.NoError(t, err)
	return destination
}

func TestWriteToolEditWithRevisionAndMetadata(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js"), []byte("const port = 3000;\n"), 0644))
	tool := NewWriteTool(newTestWorkspace(t, dir))

	readTool := NewReadTool(newTestWorkspace(t, dir))
	read, err := readTool.Execute(context.Background(), map[string]any{"file": "app.js"})
	require.NoError(t, err)
	require.True(t, read.Success)
	revision, ok := read.Metadata["revision"].(string)
	require.True(t, ok)

	result, err := tool.Execute(context.Background(), map[string]any{
		"file":          "app.js",
		"mode":          "edit",
		"old_text":      "const port = 3000;",
		"new_text":      "const port = 5173;",
		"base_revision": revision,
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "edit", result.Metadata["mode"])
	require.Equal(t, 1, result.Metadata["matched_count"])

	data, err := os.ReadFile(filepath.Join(dir, "app.js"))
	require.NoError(t, err)
	require.Equal(t, "const port = 5173;\n", string(data))
}

func TestWriteToolEditRejectsStaleOrAmbiguousTarget(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js"), []byte("x\nx\n"), 0644))
	tool := NewWriteTool(newTestWorkspace(t, dir))

	stale, err := tool.Execute(context.Background(), map[string]any{
		"file":          "app.js",
		"mode":          "edit",
		"old_text":      "x",
		"new_text":      "y",
		"base_revision": "sha256:stale",
	})
	require.NoError(t, err)
	require.False(t, stale.Success)
	require.Contains(t, stale.Error, "revision")

	readTool := NewReadTool(newTestWorkspace(t, dir))
	read, err := readTool.Execute(context.Background(), map[string]any{"file": "app.js"})
	require.NoError(t, err)
	revision := read.Metadata["revision"].(string)
	ambiguous, err := tool.Execute(context.Background(), map[string]any{
		"file":          "app.js",
		"mode":          "edit",
		"old_text":      "x",
		"new_text":      "y",
		"base_revision": revision,
	})
	require.NoError(t, err)
	require.False(t, ambiguous.Success)
	require.Contains(t, ambiguous.Error, "ambiguous")
}

func TestGrepTool(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src"), 0755))
	err := os.WriteFile(filepath.Join(dir, "src", "test.go"), []byte("hello world\nfoo bar\nhello again\n"), 0644)
	require.NoError(t, err)

	tool := NewGrepTool(newTestWorkspace(t, dir))
	result, err := tool.Execute(context.Background(), map[string]any{
		"pattern": "hello",
		"path":    ".",
		"include": "*.go",
	})
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Contains(t, result.Content, "src/test.go:1: hello world")
	assert.Contains(t, result.Content, "src/test.go:3: hello again")

	// Test missing params
	result, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	assert.False(t, result.Success)
}

func TestGlobTool(t *testing.T) {
	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a"), 0644)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(dir, "b.go"), []byte("package b"), 0644)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(dir, "c.txt"), []byte("text"), 0644)
	require.NoError(t, err)

	tool := NewGlobTool(newTestWorkspace(t, dir))
	result, err := tool.Execute(context.Background(), map[string]any{"pattern": "*.go"})
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Contains(t, result.Content, "a.go")
	assert.Contains(t, result.Content, "b.go")
	assert.NotContains(t, result.Content, "c.txt")

	// Test missing pattern
	result, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	assert.False(t, result.Success)
}

func TestBashToolSuccessFailureTimeoutAndOutputLimit(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	success, err := tool.Execute(context.Background(), map[string]any{"command": "printf 'hello'"})
	require.NoError(t, err)
	require.True(t, success.Success)
	require.Equal(t, "hello", success.Content)
	require.Equal(t, 0, success.Metadata["exit_code"])
	require.Equal(t, "bash", success.WorkspaceOps[0].Kind)

	failure, err := tool.Execute(context.Background(), map[string]any{"command": "printf 'bad' >&2; exit 3"})
	require.NoError(t, err)
	require.False(t, failure.Success)
	require.Contains(t, failure.Error, "3")
	require.Contains(t, failure.Content, "bad")

	timeout, err := tool.Execute(context.Background(), map[string]any{
		"command":    "sleep 1",
		"timeout_ms": 20,
	})
	require.NoError(t, err)
	require.False(t, timeout.Success)
	require.Contains(t, timeout.Error, "timed out")

	limited, err := tool.Execute(context.Background(), map[string]any{
		"command":          "printf '1234567890'",
		"max_output_bytes": 4,
	})
	require.NoError(t, err)
	require.True(t, limited.Success)
	require.Equal(t, "1234", limited.Content)
	require.Equal(t, true, limited.Metadata["truncated"])
}

func TestBashToolUsesWorkspaceAndStdin(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command": "pwd",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Content, dir)

	result, err = tool.Execute(context.Background(), map[string]any{
		"command": "cat",
		"stdin":   "input from stdin",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Equal(t, "input from stdin", result.Content)
}

func TestBashToolContextCancellation(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := tool.Execute(ctx, map[string]any{"command": "sleep 1"})
	require.NoError(t, err)
	require.False(t, result.Success)
	assert.Contains(t, result.Error, "canceled")
}

func TestTodoWriteTool(t *testing.T) {
	store := NewTodoStore()
	writer := NewTodoWriteTool(store)
	reader := NewTodoReadTool(store)

	result, err := writer.Execute(context.Background(), map[string]any{
		"items": []string{"task1", "task2"},
	})
	require.NoError(t, err)
	require.True(t, result.Success)

	// The write has to be visible to the read: the stub used to answer
	// "Todos updated" and "No todos" without storing anything.
	read, err := reader.Execute(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, "task1\ntask2", read.Content)

	// A malformed payload is a failure, not a silent success.
	bad, err := writer.Execute(context.Background(), map[string]any{"items": map[string]any{"task": "x"}})
	require.NoError(t, err)
	assert.False(t, bad.Success)
	assert.Contains(t, bad.Error, "array of strings")
}

func TestTodoReadTool(t *testing.T) {
	tool := NewTodoReadTool(nil)
	result, err := tool.Execute(context.Background(), nil)
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Equal(t, "No todos", result.Content)
}

// A Bash call with no timeout_ms must still get a deadline. Before this, an
// omitted timeout meant "no timeout at all": a command that never exits blocks
// the AgentTurn forever and leaves the session stuck in "running" with no
// completion or failure event (ISSUE-bash-timeout-grandchild-hang,
// ISSUE-tui-no-recovery-entry-deadlock).
func TestCommandContextAlwaysHasDeadline(t *testing.T) {
	ctx, cancel := commandContext(context.Background(), 0)
	defer cancel()
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "an omitted timeout must still produce a deadline")
	assert.Equal(t, DefaultBashTimeout, time.Until(deadline).Round(time.Second))
}

// An explicit timeout_ms is respected.
func TestCommandContextHonorsExplicitTimeout(t *testing.T) {
	ctx, cancel := commandContext(context.Background(), 50)
	defer cancel()
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	assert.LessOrEqual(t, time.Until(deadline), 50*time.Millisecond)
}

// A shell cannot resolve heron://: it hands the string to stat(), which treats
// "://" as a separator and reports "<cwd>/heron:/..." missing. That reads as a
// spelling mistake, so the refusal has to name the tool that does resolve it —
// passing the command through would cost a turn and teach the model nothing.
func TestBashToolRefusesVirtualScheme(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command": "head -3 heron://skills/demo/SKILL.md",
	})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "heron://")
	require.Contains(t, result.Error, "Read")
	require.NotContains(t, result.Error, "No such file",
		"the shell must not have run at all")
}

// A tool call knows who it is; a shell does not. Without this the only way for a
// script to learn which session it belongs to is a pointer file written by
// whoever ran last — wrong the moment two sessions overlap.
func TestBashToolInjectsCallerScopeAsEnv(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))
	ctx := types.WithToolScope(context.Background(), types.ToolScope{
		AgentID:       "agent-a",
		TeamID:        "team-1",
		TeamSessionID: "ts_1",
		FlowSessionID: "fs_1",
		FlowTurnID:    "ft_1",
		AgentTurnID:   "at_1",
	})

	result, err := tool.Execute(ctx, map[string]any{
		"command": `printf '%s|%s|%s|%s' "$HERON_FLOW_SESSION_ID" "$HERON_FLOW_TURN_ID" "$HERON_AGENT_ID" "$HERON_TEAM_SESSION_ID"`,
	})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "fs_1|ft_1|agent-a|ts_1", result.Content)
}

// Empty fields are omitted, not exported empty: a script has to be able to tell
// "the engine did not know" from "the engine knew and it was empty".
func TestBashToolOmitsEmptyScopeFields(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(types.WithToolScope(context.Background(), types.ToolScope{
		AgentID: "agent-a",
	}), map[string]any{
		"command": `printf '[%s][%s]' "${HERON_FLOW_SESSION_ID-unset}" "${HERON_AGENT_ID-unset}"`,
	})

	require.NoError(t, err)
	require.Equal(t, "[unset][agent-a]", result.Content)
}

// The engine's facts win over a configured env. A workspace that sets the same
// name is describing what its commands should see by default; it must not be
// able to make a script report an identity it does not have.
func TestBashToolScopeEnvBeatsConfiguredEnv(t *testing.T) {
	dir := t.TempDir()
	ws, err := workspace.NewLocalWithReadRoots(dir, nil, map[string]string{
		"HERON_AGENT_ID": "somebody-else",
	})
	require.NoError(t, err)
	tool := NewBashTool(ws)

	result, err := tool.Execute(types.WithToolScope(context.Background(), types.ToolScope{
		AgentID: "agent-a",
	}), map[string]any{"command": `printf '%s' "$HERON_AGENT_ID"`})

	require.NoError(t, err)
	require.Equal(t, "agent-a", result.Content)
}

func TestBashToolCwd(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(context.Background(), map[string]any{
		"command": "pwd",
		"cwd":     "sub",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Content, filepath.Join(dir, "sub"))

	result, err = tool.Execute(context.Background(), map[string]any{
		"command": "pwd",
		"cwd":     "..",
	})
	require.NoError(t, err)
	assert.False(t, result.Success)
}
