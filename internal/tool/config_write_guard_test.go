package tool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Write must refuse the Define-owned config paths so a raw write cannot look
// successful while never reloading, and must point at the Define action that
// owns the path.
func TestWriteToolRefusesConfigPathsAndNamesDefineAction(t *testing.T) {
	dir := t.TempDir()
	write := NewWriteTool(newTestWorkspace(t, dir))
	ctx := agentAContext()

	cases := []struct {
		path string
		want string
	}{
		{".agents/settings.json", "update_settings"},
		{".agents/models.json", "restart"},
		{".agents/agents/a/AGENT.md", "create_agent"},
		{".agents/teams/t1.yml", "create_team"},
		{".agents/flows/default.yml", "create_team"},
		{".agents/skills/foo/SKILL.md", "create_skill"},
		{".agents/rules/r1.md", "create_rule"},
		{".agents/crons/c1.yml", "create_cron"},
	}
	for _, tc := range cases {
		result, err := write.Execute(ctx, map[string]any{
			"file": tc.path, "content": "x", "mode": "create",
		})
		require.NoError(t, err)
		require.False(t, result.Success, "Write must refuse %s", tc.path)
		require.Contains(t, result.Error, tc.want, "the refusal must name the Define action for %s", tc.path)
		_, statErr := os.Stat(filepath.Join(dir, filepath.FromSlash(tc.path)))
		require.True(t, os.IsNotExist(statErr), "nothing may be written for %s", tc.path)
	}
}

// Write mode=edit must be refused too: the guard runs before the workspace call,
// covering all three modes.
func TestWriteToolRefusesConfigPathsInEditMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".agents", "rules", "r1.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o644))

	read := NewReadTool(newTestWorkspace(t, dir))
	readResult, err := read.Execute(agentAContext(), map[string]any{"file": ".agents/rules/r1.md"})
	require.NoError(t, err)
	require.True(t, readResult.Success, readResult.Error)
	revision, _ := readResult.Metadata["revision"].(string)

	write := NewWriteTool(newTestWorkspace(t, dir))
	result, err := write.Execute(agentAContext(), map[string]any{
		"file": ".agents/rules/r1.md", "mode": "edit",
		"base_revision": revision, "old_text": "old", "new_text": "new",
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	data, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, "old", string(data), "the edit must not land")
}

// Knowledge trees are owned by the Knowledge tool: a raw Write would skip
// scope resolution, dedup and the index rebuild, so Write refuses them and
// points at the tool that owns the tree. Ordinary files stay writable.
func TestWriteToolRefusesKnowledgeTreesAndAllowsOrdinaryFiles(t *testing.T) {
	dir := t.TempDir()
	write := NewWriteTool(newTestWorkspace(t, dir))
	ctx := agentAContext()

	for _, target := range []string{
		".agents/knowledge/shared.md",
		".agents/knowledge/topic/index.md",
		".agents/agents/a/knowledge/own.md",
		".agents/teams/t1/knowledge/team.md",
	} {
		result, err := write.Execute(ctx, map[string]any{
			"file": target, "content": "KNOWN\n", "mode": "create",
		})
		require.NoError(t, err)
		require.False(t, result.Success, "Write must refuse %s", target)
		require.Contains(t, result.Error, "Knowledge", "the refusal must name the owning tool for %s", target)
		require.NoFileExists(t, filepath.Join(dir, filepath.FromSlash(target)))
	}

	// A path merely containing .agents/ is not a config path: a project's own
	// docs stay writable.
	result, err := write.Execute(ctx, map[string]any{
		"file": "docs/agents-guide.md", "content": "hi\n", "mode": "create",
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
}

// A path spelled with "./" or backslashes must not slip past the guard.
func TestWriteToolConfigGuardNormalizesPathSpelling(t *testing.T) {
	dir := t.TempDir()
	write := NewWriteTool(newTestWorkspace(t, dir))
	ctx := agentAContext()

	// Real config root, spelled with a redundant "./"
	result, err := write.Execute(ctx, map[string]any{
		"file": "./.agents/rules/r1.md", "content": "x", "mode": "create",
	})
	require.NoError(t, err)
	require.False(t, result.Success, "a ./ spelling must still hit the config guard")
	require.Contains(t, result.Error, "create_rule")
	// Backslash spelling of a config target
	result, err = write.Execute(ctx, map[string]any{
		"file": ".agents\\skills\\foo\\SKILL.md", "content": "x", "mode": "create",
	})
	require.NoError(t, err)
	require.False(t, result.Success, "a backslash spelling must still hit the config guard")
	require.Contains(t, result.Error, "create_skill")
}

// Absolute paths, ".." spellings and symlinked directories all reach the same
// config file; none of them may slip past the write guard.
func TestWriteToolConfigGuardResolvesAbsoluteTraversalAndSymlinkPaths(t *testing.T) {
	dir := t.TempDir()
	write := NewWriteTool(newTestWorkspace(t, dir))
	ctx := agentAContext()

	// A symlinked directory inside the workspace pointing at the rules tree.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents", "rules"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, ".agents", "rules"), filepath.Join(dir, "rules-link")))
	// A symlinked directory named like a config tree, pointing elsewhere, is
	// still a config path lexically.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "elsewhere"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, ".agents", "flows")))

	cases := []struct {
		name string
		path string
		want string
	}{
		{"absolute settings", filepath.Join(dir, ".agents", "settings.json"), "update_settings"},
		{"absolute agent", filepath.Join(dir, ".agents", "agents", "a", "AGENT.md"), "create_agent"},
		{"dotdot spelling", "subdir/../.agents/settings.json", "update_settings"},
		{"dotdot rules", "subdir/../.agents/rules/r1.md", "create_rule"},
		{"symlinked directory", "rules-link/r1.md", "create_rule"},
		{"symlink at config path", ".agents/flows/default.yml", "create_team"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := write.Execute(ctx, map[string]any{
				"file": tc.path, "content": "x", "mode": "create",
			})
			require.NoError(t, err)
			require.False(t, result.Success, "Write must refuse %s", tc.path)
			require.Contains(t, result.Error, tc.want)
		})
	}
	// Nothing landed through the symlink or the symlink target.
	_, statErr := os.Stat(filepath.Join(dir, ".agents", "rules", "r1.md"))
	require.True(t, os.IsNotExist(statErr))
	_, statErr = os.Stat(filepath.Join(dir, "elsewhere", "default.yml"))
	require.True(t, os.IsNotExist(statErr))
	_, statErr = os.Stat(filepath.Join(dir, ".agents", "settings.json"))
	require.True(t, os.IsNotExist(statErr))

	// Knowledge trees stay refused through an absolute path too.
	result, err := write.Execute(ctx, map[string]any{
		"file": filepath.Join(dir, ".agents", "knowledge", "abs.md"), "content": "KNOWN\n", "mode": "create",
	})
	require.NoError(t, err)
	require.False(t, result.Success, "Write must refuse an absolute knowledge path")
	require.Contains(t, result.Error, "Knowledge")

	// Read is unaffected by the write guard.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents", "knowledge"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "knowledge", "abs.md"), []byte("KNOWN\n"), 0o644))
	read := NewReadTool(newTestWorkspace(t, dir))
	readResult, err := read.Execute(ctx, map[string]any{"file": ".agents/knowledge/abs.md"})
	require.NoError(t, err)
	require.True(t, readResult.Success, readResult.Error)
	require.Contains(t, readResult.Content, "KNOWN")
}

// A sibling directory whose name merely starts with ".agents" is not the
// config root and must stay writable (segment-level comparison, not prefix).
func TestWriteToolConfigGuardDoesNotMatchPrefixLookalikes(t *testing.T) {
	dir := t.TempDir()
	write := NewWriteTool(newTestWorkspace(t, dir))
	ctx := agentAContext()

	result, err := write.Execute(ctx, map[string]any{
		"file": ".agents-data/notes.md", "content": "hi\n", "mode": "create",
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.FileExists(t, filepath.Join(dir, ".agents-data", "notes.md"))
}
