package skillsync

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func builtinTree(version string) fstest.MapFS {
	return fstest.MapFS{
		"heron-meta/SKILL.md":             {Data: []byte(version)},
		"heron-meta/references/report.md": {Data: []byte("report " + version + "\n")},
		"heron-ai-config/SKILL.md":        {Data: []byte("config " + version + "\n")},
	}
}

// A workspace that never received the built-in skills gets them.
func TestSyncInstallsMissingSkills(t *testing.T) {
	root := t.TempDir()
	result, err := Sync(root, builtinTree("v1"), "0.0.49")

	require.NoError(t, err)
	require.Len(t, result.Added, 3)
	content, err := os.ReadFile(filepath.Join(root, ".agents/skills/heron-meta/SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "v1", string(content))
	require.FileExists(t, filepath.Join(root, ".agents/skills", StampName("skills")))
}

// An upgraded engine replaces what it wrote last time.
func TestSyncUpdatesUntouchedFiles(t *testing.T) {
	root := t.TempDir()
	_, err := Sync(root, builtinTree("v1"), "0.0.49")
	require.NoError(t, err)

	result, err := Sync(root, builtinTree("v2"), "0.0.50")
	require.NoError(t, err)
	require.Len(t, result.Updated, 3)
	content, _ := os.ReadFile(filepath.Join(root, ".agents/skills/heron-meta/SKILL.md"))
	require.Equal(t, "v2", string(content))
}

// A file a person edited is theirs: the sync says it kept it rather than
// overwriting an edit and losing the reasoning behind it.
func TestSyncLeavesEditedFilesAlone(t *testing.T) {
	root := t.TempDir()
	_, err := Sync(root, builtinTree("v1"), "0.0.49")
	require.NoError(t, err)

	edited := filepath.Join(root, ".agents/skills/heron-meta/SKILL.md")
	require.NoError(t, os.WriteFile(edited, []byte("mine"), 0o644))

	result, err := Sync(root, builtinTree("v2"), "0.0.50")
	require.NoError(t, err)
	require.Contains(t, result.Skipped, "skills/heron-meta/SKILL.md")
	content, _ := os.ReadFile(edited)
	require.Equal(t, "mine", string(content), "the edit survives an upgrade")
}

// A skill the engine stopped shipping disappears only if nobody changed it.
func TestSyncRemovesUntouchedFilesThatWereDropped(t *testing.T) {
	root := t.TempDir()
	_, err := Sync(root, builtinTree("v1"), "0.0.49")
	require.NoError(t, err)

	smaller := fstest.MapFS{"heron-meta/SKILL.md": {Data: []byte("v2")}}
	result, err := Sync(root, smaller, "0.0.50")
	require.NoError(t, err)
	require.NotEmpty(t, result.Removed)
	require.NoFileExists(t, filepath.Join(root, ".agents/skills/heron-ai-config/SKILL.md"))
}

// A workspace file the engine never wrote is not the engine's to delete.
func TestSyncNeverDeletesForeignFiles(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, ".agents/skills/my-skill/SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(own), 0o755))
	require.NoError(t, os.WriteFile(own, []byte("hand written"), 0o644))

	result, err := Sync(root, builtinTree("v1"), "0.0.49")
	require.NoError(t, err)
	require.Empty(t, result.Removed)
	require.FileExists(t, own)
}

// A tree written by an older engine has no stamp, so nothing distinguishes a
// drifted copy from an edit. An operator says so once instead.
func TestSyncWithForceReplacesDriftedCopies(t *testing.T) {
	root := t.TempDir()
	drifted := filepath.Join(root, ".agents/skills/heron-meta/SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(drifted), 0o755))
	require.NoError(t, os.WriteFile(drifted, []byte("old engine"), 0o644))

	result, err := SyncWith(root, builtinTree("v2"), "0.0.50", true)
	require.NoError(t, err)
	require.Contains(t, result.Updated, "skills/heron-meta/SKILL.md")
	content, _ := os.ReadFile(drifted)
	require.Equal(t, "v2", string(content))
}

// Agents and Teams are loaded from the binary, so a workspace copy is optional.
// A definition nobody copied needs no file; a copy that exists is kept current by
// the same rules as a skill.
func TestSyncKindOnlyExistingUpdatesCopiesButCreatesNone(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{
		"meta/AGENT.md": {Data: []byte("shipped v2")},
		"other/AGENT.md": {Data: []byte("shipped other")},
	}

	// No copy yet: nothing is written.
	first, err := SyncKind(root, source, "v2", Options{Kind: "agents", OnlyExisting: true})
	require.NoError(t, err)
	require.Empty(t, first.Added)
	require.NoFileExists(t, filepath.Join(root, ".agents/agents/meta/AGENT.md"))

	// A copy the previous sync wrote is brought forward.
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents/agents/meta"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents/agents/meta/AGENT.md"), []byte("shipped v1"), 0o644))
	require.NoError(t, writeStamp(filepath.Join(root, ".agents/agents", StampName("agents")), Stamp{
		Version: "v1",
		Files:   map[string]string{"agents/meta/AGENT.md": hash([]byte("shipped v1"))},
	}))

	second, err := SyncKind(root, source, "v2", Options{Kind: "agents", OnlyExisting: true})
	require.NoError(t, err)
	require.Equal(t, []string{"agents/meta/AGENT.md"}, second.Updated)

	content, err := os.ReadFile(filepath.Join(root, ".agents/agents/meta/AGENT.md"))
	require.NoError(t, err)
	require.Equal(t, "shipped v2", string(content))

	// And the untouched third definition is still absent.
	require.NoFileExists(t, filepath.Join(root, ".agents/agents/other/AGENT.md"))
}

// An edited copy is never replaced, whichever kind it belongs to.
func TestSyncKindKeepsEditedCopy(t *testing.T) {
	root := t.TempDir()
	source := fstest.MapFS{"meta/AGENT.md": {Data: []byte("shipped v2")}}
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents/agents/meta"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents/agents/meta/AGENT.md"), []byte("my edit"), 0o644))
	require.NoError(t, writeStamp(filepath.Join(root, ".agents/agents", StampName("agents")), Stamp{
		Version: "v1",
		Files:   map[string]string{"agents/meta/AGENT.md": hash([]byte("shipped v1"))},
	}))

	result, err := SyncKind(root, source, "v2", Options{Kind: "agents", OnlyExisting: true})
	require.NoError(t, err)
	require.Equal(t, []string{"agents/meta/AGENT.md"}, result.Skipped)

	content, err := os.ReadFile(filepath.Join(root, ".agents/agents/meta/AGENT.md"))
	require.NoError(t, err)
	require.Equal(t, "my edit", string(content))
}
