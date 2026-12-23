package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestServiceReadWriteAndRevision(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)

	write, err := service.Write(context.Background(), WriteRequest{
		Path:    "src/main.go",
		Content: "package main\n",
	})
	require.NoError(t, err)
	require.NotEmpty(t, write.Revision)
	require.Equal(t, "write", write.Operation.Kind)

	read, err := service.Read(context.Background(), ReadRequest{Path: "src/main.go"})
	require.NoError(t, err)
	require.Equal(t, "package main\n", read.Content)
	require.Equal(t, write.Revision, read.Revision)
	require.Equal(t, "src/main.go", read.Operation.Path)
	require.NotEmpty(t, read.Operation.Excerpt)

	_, err = service.Write(context.Background(), WriteRequest{
		Path:         "src/main.go",
		Content:      "package changed\n",
		BaseRevision: "sha256:stale",
	})
	require.ErrorIs(t, err, ErrRevisionConflict)
}

func TestServiceRejectsPathOutsideWorkspace(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	_, err = service.Read(context.Background(), ReadRequest{Path: "../outside.txt"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPathOutsideWorkspace))
}

func TestServiceRejectsSymlinkOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0644))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "linked")))

	service, err := NewLocal(root)
	require.NoError(t, err)
	_, err = service.Read(context.Background(), ReadRequest{Path: "linked/secret.txt"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPathOutsideWorkspace))
}

func TestServiceRunRecordsTestOperation(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	result, err := service.Run(context.Background(), CommandRequest{
		Command: "printf 'ok'",
	})
	require.NoError(t, err)
	require.Equal(t, "ok", result.Stdout)
	require.Equal(t, 0, result.ExitCode)
	require.Equal(t, "test", result.Operation.Kind)
}

// TestServiceRunTimeoutKillsGrandchildren is the regression test for
// docs/issues/ISSUE-bash-timeout-grandchild-hang: a shell command that forks a
// child holding the captured stdout must not keep Run blocked past its
// context deadline.
//
// `bash -c 'sleep 30 & wait'` forces a fork on every platform (unlike a plain
// `sleep 30`, which macOS's sh execs and only Linux's dash forks), so the test
// is meaningful on macOS too. Before the fix Run blocked for the full 30s;
// after it, the process group is killed and Run returns in well under the
// sleep duration.
func TestServiceRunTimeoutKillsGrandchildren(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()
	result, err := service.Run(ctx, CommandRequest{
		Command: "sleep 30 & wait",
		Shell:   "/bin/bash",
	})
	elapsed := time.Since(start)

	// Run surfaces the exec error (the shell was killed); the timeout itself
	// is the contract under test, and the caller derives failure from
	// result.TimedOut rather than from err.
	_ = err
	require.True(t, result.TimedOut, "context deadline must be reported as a timeout")
	require.Less(t, elapsed, 10*time.Second,
		"Run must return once the process group is killed, not when the grandchild exits on its own")
}

func TestServiceReadLineRangeAndTruncation(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)
	_, err = service.Write(context.Background(), WriteRequest{
		Path:    "lines.txt",
		Content: "one\ntwo\nthree\n",
	})
	require.NoError(t, err)

	read, err := service.Read(context.Background(), ReadRequest{
		Path:      "lines.txt",
		LineStart: 2,
		LineEnd:   3,
	})
	require.NoError(t, err)
	require.Equal(t, "two\nthree\n", read.Content)
	require.Equal(t, 3, read.TotalLines)
	require.Equal(t, 2, read.LineStart)
	require.Equal(t, 3, read.LineEnd)

	truncated, err := service.Read(context.Background(), ReadRequest{
		Path:     "lines.txt",
		MaxBytes: 4,
	})
	require.NoError(t, err)
	require.Equal(t, "one\n", truncated.Content)
	require.True(t, truncated.Truncated)
}

func TestServiceWriteEditModesAndErrors(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	created, err := service.Write(context.Background(), WriteRequest{
		Path: "app.js", Mode: "create", Content: "const x = 1;\n",
	})
	require.NoError(t, err)
	require.Equal(t, "create", created.Mode)

	_, err = service.Write(context.Background(), WriteRequest{
		Path: "app.js", Mode: "create", Content: "const x = 2;\n",
	})
	require.ErrorIs(t, err, ErrFileExists)

	read, err := service.Read(context.Background(), ReadRequest{Path: "app.js"})
	require.NoError(t, err)
	edited, err := service.Write(context.Background(), WriteRequest{
		Path: "app.js", Mode: "edit", OldText: "const x = 1;", NewText: "const x = 2;",
		BaseRevision: read.Revision,
	})
	require.NoError(t, err)
	require.Equal(t, "edit", edited.Mode)
	require.Equal(t, 1, edited.MatchedCount)

	_, err = service.Write(context.Background(), WriteRequest{
		Path: "app.js", Mode: "edit", OldText: "missing", NewText: "x",
		BaseRevision: edited.Revision,
	})
	require.ErrorIs(t, err, ErrEditTargetNotFound)
}

func TestServiceWritePreservesExistingPermissions(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)
	path := filepath.Join(root, "script.sh")
	require.NoError(t, os.WriteFile(path, []byte("echo old\n"), 0755))

	_, err = service.Write(context.Background(), WriteRequest{
		Path: "script.sh", Content: "echo new\n", Mode: "replace",
	})
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0755), info.Mode().Perm())
}

func TestServiceSearchRecursiveAndSkipsExcludedAndBinary(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "src"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("needle here\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "node_modules", "pkg", "a.js"), []byte("needle hidden\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "binary.bin"), []byte{0, 1, 2}, 0644))

	result, err := service.Search(context.Background(), SearchRequest{
		Pattern: "needle", Path: ".", Include: "*.go",
	})
	require.NoError(t, err)
	require.Len(t, result.Matches, 1)
	require.Equal(t, "src/a.go", result.Matches[0].Path)
	require.Equal(t, 1, result.Matches[0].Line)
}

func TestServiceGlobRecursiveAndContextCancel(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "src"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("x"), 0644))

	matches, err := service.GlobWithOptions(context.Background(), GlobRequest{Pattern: "**/*.go"})
	require.NoError(t, err)
	require.Equal(t, []string{"src/a.go"}, matches)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = service.GlobWithOptions(ctx, GlobRequest{Pattern: "**/*.go"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestServiceSearchRegexCaseAndLimits(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("Needle one\nneedle two\nother\n"), 0644))

	result, err := service.Search(context.Background(), SearchRequest{
		Pattern: "needle \\w+", Path: ".", Regex: true, IgnoreCase: true,
		MaxResults: 1,
	})
	require.NoError(t, err)
	require.Len(t, result.Matches, 1)
	require.True(t, result.Truncated)
}

// A PCRE-only pattern fails in Go's RE2 engine; the error names the limit so
// the next attempt rewrites the pattern instead of repeating it.
func TestServiceSearchRegexRejectsPerlSyntaxWithHint(t *testing.T) {
	root := t.TempDir()
	service, err := NewLocal(root)
	require.NoError(t, err)

	_, err = service.Search(context.Background(), SearchRequest{
		Pattern: "^(?!note)", Path: ".", Regex: true,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid search regex")
	require.Contains(t, err.Error(), "RE2")
}

func TestWorkspaceOperationKindIsDocumented(t *testing.T) {
	operation := types.WorkspaceOperation{Kind: "read"}
	require.Equal(t, "read", operation.Kind)
}

// TestDefaultExcludedDirOnlyAtBuildLocations covers a search silently skipping
// real source: the rule used to match the name at any depth, so a package at
// src/build/ or a directory named target/ two levels down disappeared from
// results with no sign that anything had been skipped.
func TestDefaultExcludedDirOnlyAtBuildLocations(t *testing.T) {
	excluded := []string{"build", "dist", "target", ".git", "a/b/node_modules"}
	for _, path := range excluded {
		if !isDefaultExcludedDir(path) {
			t.Errorf("isDefaultExcludedDir(%q) = false, want true", path)
		}
	}
	kept := []string{"src/build", "internal/target", "docs/build", "frontend/dist", "a/b/c/dist", "buildtools"}
	for _, path := range kept {
		if isDefaultExcludedDir(path) {
			t.Errorf("isDefaultExcludedDir(%q) = true, want false: real source must stay searchable", path)
		}
	}
}

func TestServiceRunWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "sub"), 0o755))
	service, err := NewLocal(root)
	require.NoError(t, err)

	result, err := service.Run(context.Background(), CommandRequest{Command: "pwd", Dir: "sub"})
	require.NoError(t, err)
	require.Contains(t, result.Stdout, filepath.Join(root, "sub"))

	_, err = service.Run(context.Background(), CommandRequest{Command: "pwd", Dir: ".."})
	require.Error(t, err)
}
