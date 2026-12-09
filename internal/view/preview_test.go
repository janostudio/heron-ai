package view

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/stretchr/testify/require"
)

func previewTestHandler(t *testing.T) *Handler {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "note.md"), []byte("one\ntwo\nthree\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644))
	long := strings.Repeat("line\n", 1200)
	require.NoError(t, os.WriteFile(filepath.Join(root, "long.txt"), []byte(long), 0o644))

	// NewLocalWithReadRoots is the same backend a run builds for a local
	// workspace, so the handler is exercised against the real resolution rules
	// rather than a stand-in that might be more permissive.
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)
	return h
}

func previewCall(t *testing.T, h *Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.HandlePreview(rec, httptest.NewRequest(http.MethodGet, "/api/preview?"+query, nil))
	return rec
}

func decodePreview(t *testing.T, rec *httptest.ResponseRecorder) previewView {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body previewView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

func TestPreviewReturnsTheRequestedFile(t *testing.T) {
	h := previewTestHandler(t)
	body := decodePreview(t, previewCall(t, h, "path=docs/note.md"))
	require.Equal(t, "one\ntwo\nthree\n", body.Content)
	require.Equal(t, 1, body.LineStart)
	require.Equal(t, 3, body.LineEnd)
	require.Equal(t, 3, body.TotalLines)
	require.False(t, body.Truncated)
	require.False(t, body.Binary)
}

// A long file answers with a window and says where the window stopped: without
// the position a reader cannot tell a 400-line file from the top of a 40k-line
// one.
func TestPreviewWindowsLongFiles(t *testing.T) {
	h := previewTestHandler(t)
	body := decodePreview(t, previewCall(t, h, "path=long.txt"))
	require.Equal(t, 1200, body.TotalLines)
	require.Equal(t, previewDefaultLines, body.LineEnd)
	require.True(t, body.Truncated)

	next := decodePreview(t, previewCall(t, h, "path=long.txt&line_start=401"))
	require.Equal(t, 401, next.LineStart)
	require.Equal(t, 800, next.LineEnd)
}

// The panel is a file tool with no identity, so it may open what a tool may
// open — and nothing outside the workspace, however the path is spelled.
func TestPreviewRefusesPathsOutsideTheWorkspace(t *testing.T) {
	h := previewTestHandler(t)
	for _, query := range []string{
		"path=../../etc/passwd",
		"path=/etc/passwd",
		"path=docs/../../etc/passwd",
	} {
		rec := previewCall(t, h, query)
		require.Equal(t, http.StatusNotFound, rec.Code, query+" must not be readable")
	}
}

func TestPreviewRefusesMissingPath(t *testing.T) {
	h := previewTestHandler(t)
	rec := previewCall(t, h, "path=")
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// A NUL byte is what the page cannot lay out; answering with the bytes would
// only reach the browser as replacement glyphs.
func TestPreviewFlagsBinaryFiles(t *testing.T) {
	h := previewTestHandler(t)
	body := decodePreview(t, previewCall(t, h, "path=blob.bin"))
	require.True(t, body.Binary)
	require.Empty(t, body.Content)
}

func TestPreviewWithoutWorkspaceIsUnavailable(t *testing.T) {
	h := &Handler{}
	rec := previewCall(t, h, "path=docs/note.md")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code,
		"a handler with no backend must say so rather than open files itself")
}
