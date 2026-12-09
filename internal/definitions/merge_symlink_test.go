package definitions

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A symlinked skill directory has to survive into the staging tree. It is a
// common way to share one skills checkout between workspaces, and filepath.WalkDir
// does not descend into a link — so the copy used to drop it, the loader could not
// find the skill, and a tree that loaded fine refused every save with "missing
// skill".
func TestCopyTreeMirrorsSymlinkedSkill(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(t.TempDir(), "shared-skill")
	require.NoError(t, os.MkdirAll(shared, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(shared, "SKILL.md"),
		[]byte("---\nname: shared-skill\n---\n"), 0o644))

	src := filepath.Join(root, "src")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "skills"), 0o755))
	require.NoError(t, os.Symlink(shared, filepath.Join(src, "skills", "shared-skill")))

	dst := filepath.Join(root, "dst")
	require.NoError(t, copyTree(src, dst))

	mirrored := filepath.Join(dst, "skills", "shared-skill", "SKILL.md")
	info, err := os.Lstat(mirrored)
	require.NoError(t, err, "the linked skill must exist in the mirror")
	require.True(t, info.Mode().IsRegular(),
		"the mirror holds the content, not the link: validation must read it in place")
	body, err := os.ReadFile(mirrored)
	require.NoError(t, err)
	require.Contains(t, string(body), "name: shared-skill")
}

// A link that resolves to nothing cannot be a definition; it must not fail the
// copy, or one stale link would block every write in the tree.
func TestCopyTreeSkipsDanglingLink(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "skills"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(src, "nowhere"), filepath.Join(src, "skills", "gone")))

	dst := filepath.Join(t.TempDir(), "dst")
	require.NoError(t, copyTree(src, dst))
	_, err := os.Lstat(filepath.Join(dst, "skills", "gone"))
	require.True(t, os.IsNotExist(err), "a dangling link is skipped, not reproduced")
}

// A link pointing at its own ancestor must terminate: without the resolved-path
// guard the mirror walks forever.
func TestCopyTreeStopsOnCyclicLink(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	inner := filepath.Join(src, "skills", "loop")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	require.NoError(t, os.Symlink(src, filepath.Join(inner, "up")))

	done := make(chan error, 1)
	go func() { done <- copyTree(src, filepath.Join(t.TempDir(), "dst")) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("copyTree did not terminate on a cyclic symlink")
	}
}
