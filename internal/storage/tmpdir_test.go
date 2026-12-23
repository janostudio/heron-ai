package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSessionTmpDirNamesTheCallersOwnDirectory(t *testing.T) {
	require.Equal(t, ".agents/data/sessions/fs_abc/tmp", SessionTmpDir("fs_abc"))
	require.Equal(t, "", SessionTmpDir(""))
	require.Equal(t, "", SessionTmpDir("../other"), "a path escape is not a temporary directory")
	require.Equal(t, "", SessionTmpDir("fs/1"), "a slash cannot name one directory")
	require.Equal(t, "", SessionTmpDir(".."), "dot segments are not ids")
}

func TestEnsureSessionTmpCreatesAndRemoves(t *testing.T) {
	root := t.TempDir()
	dir := EnsureSessionTmp(root, "fs_abc")
	require.Equal(t, filepath.Join(root, ".agents", "data", "sessions", "fs_abc", "tmp"), dir)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir())

	fs := NewFileStore(root)
	require.NoError(t, fs.Write(".agents/data/sessions/fs_abc/tmp/notes/a.txt", []byte("x")))
	require.True(t, fs.Exists(".agents/data/sessions/fs_abc/tmp/notes/a.txt"))

	require.NoError(t, RemoveSessionTmp(fs, "fs_abc"))
	require.False(t, fs.Exists(".agents/data/sessions/fs_abc/tmp/notes/a.txt"))
	require.NoError(t, RemoveSessionTmp(fs, "fs_abc"), "removal is idempotent")
}

func TestPruneSessionTmpDropsOnlyExpiredDirectories(t *testing.T) {
	root := t.TempDir()
	fs := NewFileStore(root)
	oldDir := EnsureSessionTmp(root, "fs_old")
	freshDir := EnsureSessionTmp(root, "fs_fresh")
	require.NotEmpty(t, oldDir)
	require.NotEmpty(t, freshDir)

	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(oldDir, oldTime, oldTime))

	require.NoError(t, PruneSessionTmp(fs, 7*24*time.Hour, time.Now()))
	require.NoDirExists(t, oldDir)
	require.DirExists(t, freshDir)
}
