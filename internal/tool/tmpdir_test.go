package tool

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func sessionScopeContext(sessionID string) context.Context {
	return types.WithToolScope(context.Background(), types.ToolScope{
		AgentID:       "a",
		TeamID:        "t1",
		FlowSessionID: sessionID,
	})
}

func TestFileToolsWriteAndReadOwnSessionTmp(t *testing.T) {
	dir := knowledgeTree(t)
	write := NewWriteTool(newTestWorkspace(t, dir))
	read := NewReadTool(newTestWorkspace(t, dir))
	ctx := sessionScopeContext("fs_1")

	result, err := write.Execute(ctx, map[string]any{
		"file":    ".agents/data/sessions/fs_1/tmp/query/jobs.json",
		"content": "{\"jobs\":[]}\n",
		"mode":    "create",
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.FileExists(t, filepath.Join(dir, ".agents/data/sessions/fs_1/tmp/query/jobs.json"))

	readResult, err := read.Execute(ctx, map[string]any{"file": ".agents/data/sessions/fs_1/tmp/query/jobs.json"})
	require.NoError(t, err)
	require.True(t, readResult.Success, readResult.Error)
	require.Contains(t, readResult.Content, `"jobs"`)

	// Another session's temporary directory stays unreachable, and the rest of
	// .agents/data stays denied.
	other, err := write.Execute(ctx, map[string]any{
		"file": ".agents/data/sessions/fs_2/tmp/stolen.txt", "content": "x", "mode": "create",
	})
	require.NoError(t, err)
	require.False(t, other.Success)
	require.NoFileExists(t, filepath.Join(dir, ".agents/data/sessions/fs_2/tmp/stolen.txt"))

	escaped, err := read.Execute(ctx, map[string]any{"file": ".agents/data/sessions/fs-1/agent.jsonl"})
	require.NoError(t, err)
	require.False(t, escaped.Success)
}

func TestBashInjectsAndCreatesSessionTmpDir(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(newTestWorkspace(t, dir))

	result, err := tool.Execute(sessionScopeContext("fs_1"), map[string]any{
		"command": `printf '%s' "$HERON_TMP_DIR" && printf 'ok' > "$HERON_TMP_DIR/out.txt"`,
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, filepath.Join(dir, ".agents/data/sessions/fs_1/tmp"), result.Content)
	data, readErr := os.ReadFile(filepath.Join(dir, ".agents/data/sessions/fs_1/tmp/out.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "ok", string(data))
}

func TestGrepAndGlobSeeOnlyOwnSessionTmp(t *testing.T) {
	dir := knowledgeTree(t)
	for _, relative := range []string{
		".agents/data/sessions/fs_1/tmp/notes.txt",
		".agents/data/sessions/fs_2/tmp/notes.txt",
		".agents/data/sessions/fs-1/leak.txt",
	} {
		full := filepath.Join(dir, filepath.FromSlash(relative))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte("TMP_NEEDLE\n"), 0o644))
	}
	ctx := sessionScopeContext("fs_1")

	grep := NewGrepTool(newTestWorkspace(t, dir))
	search, err := grep.Execute(ctx, map[string]any{"pattern": "TMP_NEEDLE", "path": "."})
	require.NoError(t, err)
	require.True(t, search.Success, search.Error)
	require.Contains(t, search.Content, ".agents/data/sessions/fs_1/tmp/notes.txt")
	require.NotContains(t, search.Content, ".agents/data/sessions/fs_2/tmp/")
	require.NotContains(t, search.Content, "leak.txt")

	glob := NewGlobTool(newTestWorkspace(t, dir))
	listed, err := glob.Execute(ctx, map[string]any{"pattern": "**/*.txt"})
	require.NoError(t, err)
	require.True(t, listed.Success, listed.Error)
	require.Contains(t, listed.Content, ".agents/data/sessions/fs_1/tmp/notes.txt")
	require.NotContains(t, listed.Content, ".agents/data/sessions/fs_2/tmp/")
	require.NotContains(t, listed.Content, "leak.txt")
}
