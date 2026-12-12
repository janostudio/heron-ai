package knowledge

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// The Bash gate withholds a tool for a tree that actually hides something, so
// the same question has to be answered the same way here: a missing directory,
// an empty one, and one holding only index.md all protect nothing.
func TestHasPrivateEntriesCountsOnlyLoadableEntries(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	ctx := context.Background()

	has, err := HasPrivateEntries(ctx, files, "holder")
	require.NoError(t, err)
	require.False(t, has, "a missing tree hides nothing")

	require.NoError(t, files.Write(PrivateAgentDir("holder")+"/index.md", []byte("# index\n")))
	has, err = HasPrivateEntries(ctx, files, "holder")
	require.NoError(t, err)
	require.False(t, has, "index.md is the index, not an entry")

	require.NoError(t, files.Write(PrivateAgentDir("holder")+"/a.md", []byte("---\nid: a\n---\nbody\n")))
	has, err = HasPrivateEntries(ctx, files, "holder")
	require.NoError(t, err)
	require.True(t, has)
}

// Archived entries are skipped by Load, and the path filter hides them from
// everyone else for the same reason, so they do not count as knowledge worth
// withholding a tool for.
func TestHasPrivateEntriesIgnoresArchivedOnlyTree(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	ctx := context.Background()

	require.NoError(t, files.Write(PrivateAgentDir("holder")+"/old.md",
		[]byte("---\nid: old\nstatus: archived\n---\nbody\n")))

	has, err := HasPrivateEntries(ctx, files, "holder")
	require.NoError(t, err)
	require.False(t, has)
}

// No store or no owner means there is no tree to ask about, which is "no", not
// an error: nothing failed.
func TestHasPrivateEntriesWithoutStoreOrOwner(t *testing.T) {
	has, err := HasPrivateEntries(context.Background(), nil, "holder")
	require.NoError(t, err)
	require.False(t, has)

	has, err = HasPrivateEntries(context.Background(), storage.NewFileStore(t.TempDir()), "")
	require.NoError(t, err)
	require.False(t, has)
}

// A tree that exists but cannot be listed is reported, not folded into "no":
// the tool gate fails closed on it and the load-time check has to know that
// something went wrong rather than that there was nothing there.
func TestHasPrivateEntriesReportsUnreadableTree(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	require.NoError(t, files.Write(PrivateAgentDir("holder"), []byte("not a directory")))

	_, err := HasPrivateEntries(context.Background(), files, "holder")
	require.Error(t, err)
}
