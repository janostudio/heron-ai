package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWriteRootAllowsWritingOutsideWorkspace: worktrees kept beside the
// workspace must be writable by the file tools; without a write root every
// Write there is refused as "path escapes workspace" and the model falls back
// to Bash, which bypasses the tool boundary.
func TestWriteRootAllowsWritingOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	slots := t.TempDir()
	target := filepath.Join(slots, "slot-1", "internal", "x.go")

	service, err := NewLocalWithRoots(root, nil, []string{slots})
	require.NoError(t, err)

	result, err := service.Write(context.Background(), WriteRequest{Path: target, Content: "package x\n", Mode: "create"})
	require.NoError(t, err)
	require.NotEmpty(t, result.Revision)
	data, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, "package x\n", string(data))

	read, err := service.Read(context.Background(), ReadRequest{Path: target})
	require.NoError(t, err)
	require.Contains(t, read.Content, "package x")
}

// A read root stays read-only even when write roots are configured.
func TestReadRootStaysReadOnlyWithWriteRoots(t *testing.T) {
	root := t.TempDir()
	readOnly := t.TempDir()
	writable := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(readOnly, "notes.md"), []byte("n"), 0o644))

	service, err := NewLocalWithRoots(root, []string{readOnly}, []string{writable})
	require.NoError(t, err)

	_, err = service.Write(context.Background(), WriteRequest{Path: filepath.Join(readOnly, "notes.md"), Content: "x"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPathOutsideWorkspace))

	_, err = service.Write(context.Background(), WriteRequest{Path: filepath.Join(readOnly, "new.md"), Content: "x", Mode: "create"})
	require.Error(t, err)
}

// Outside both lists stays refused — including a sibling of the write root.
func TestWriteRootIsNotAncestorGrant(t *testing.T) {
	root := t.TempDir()
	parent := t.TempDir()
	allowed := filepath.Join(parent, "slot-1")
	sibling := filepath.Join(parent, "slot-2")
	require.NoError(t, os.MkdirAll(allowed, 0o755))
	require.NoError(t, os.MkdirAll(sibling, 0o755))

	service, err := NewLocalWithRoots(root, nil, []string{allowed})
	require.NoError(t, err)

	_, err = service.Write(context.Background(), WriteRequest{Path: filepath.Join(sibling, "x.go"), Content: "x", Mode: "create"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPathOutsideWorkspace))
}

// A symlink inside a write root that escapes it must not widen the grant.
func TestWriteRootDoesNotFollowEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	slots := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(slots, "escape")))

	service, err := NewLocalWithRoots(root, nil, []string{slots})
	require.NoError(t, err)

	_, err = service.Write(context.Background(), WriteRequest{Path: filepath.Join(slots, "escape", "x.go"), Content: "x", Mode: "create"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPathOutsideWorkspace))
}
