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

func previewListCall(t *testing.T, h *Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.HandlePreviewList(rec, httptest.NewRequest(http.MethodGet, "/api/preview/list?"+query, nil))
	return rec
}

// The panel cannot ask a reader to remember a tree, so it lists one: directories
// before files, and the same path spelling the read path accepts back.
func TestPreviewListNamesOneDirectory(t *testing.T) {
	h := previewTestHandler(t)

	rec := previewListCall(t, h, "path=docs")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body previewListView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "docs", body.Path)
	require.Len(t, body.Entries, 1)
	require.Equal(t, "note.md", body.Entries[0].Name)
	require.False(t, body.Entries[0].Dir)
}

func TestPreviewListPutsDirectoriesFirst(t *testing.T) {
	root := t.TempDir() // this test owns its tree, so the layout is unambiguous
	require.NoError(t, os.MkdirAll(filepath.Join(root, "zeta"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "alpha.txt"), []byte("x"), 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	listing := &Handler{}
	listing.SetWorkspace(ws)

	rec := previewListCall(t, listing, "path=.")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body previewListView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Entries, 2)
	// alpha.txt and zeta/: the directory sorts first even though "alpha"
	// precedes it alphabetically.
	require.True(t, body.Entries[0].Dir, "a directory must sort before files")
	require.Equal(t, "zeta", body.Entries[0].Name)
}

func TestPreviewListRefusesOutsideTheWorkspace(t *testing.T) {
	h := previewTestHandler(t)
	rec := previewListCall(t, h, "path=../../etc")
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestPreviewRootsAlwaysNamesTheWorkspace(t *testing.T) {
	h := previewTestHandler(t)
	roots := h.previewRoots()
	require.NotEmpty(t, roots)
	require.Equal(t, ".", roots[0].Path)
}

// A workspace read may open a credential file; a page that renders it can end up
// in a screenshot. The refusal is by name and it is explicit, not silent.
func TestPreviewRefusesCredentialFiles(t *testing.T) {
	h := previewTestHandler(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".credentials"), []byte("GITHUB_TOKEN=x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "server.pem"), []byte("-----BEGIN"), 0o600))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	guard := &Handler{}
	guard.SetWorkspace(ws)

	for _, name := range []string{".credentials", "server.pem"} {
		rec := previewCall(t, guard, "path="+name)
		// Absent rather than forbidden: a distinct refusal would confirm that a
		// credential file is there.
		require.Equal(t, http.StatusNotFound, rec.Code, name+" must not be rendered in the page")
	}

	listing := previewListCall(t, guard, "path=.")
	require.Equal(t, http.StatusOK, listing.Code)
	require.NotContains(t, listing.Body.String(), ".credentials")
	require.NotContains(t, listing.Body.String(), "server.pem")
	_ = h
}

// The download path sends bytes, and it refuses the same names the reader path
// refuses — a credential file is not less of a credential for being sent as an
// attachment.
func TestPreviewRawSendsBytesAndRefusesCredentials(t *testing.T) {
	h := previewTestHandler(t)
	rec := httptest.NewRecorder()
	h.HandlePreviewRaw(rec, httptest.NewRequest(http.MethodGet, "/api/preview/raw?path=docs/note.md", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "one\ntwo\nthree\n", rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Disposition"), "note.md")

	denied := httptest.NewRecorder()
	h.HandlePreviewRaw(denied, httptest.NewRequest(http.MethodGet, "/api/preview/raw?path=.credentials", nil))
	require.Equal(t, http.StatusNotFound, denied.Code)

	outside := httptest.NewRecorder()
	h.HandlePreviewRaw(outside, httptest.NewRequest(http.MethodGet, "/api/preview/raw?path=../../etc/passwd", nil))
	require.Equal(t, http.StatusNotFound, outside.Code)
}

func TestPlanPreviewClassifiesByName(t *testing.T) {
	require.Equal(t, PreviewImage, planPreview("shot.PNG"), "extension match is case-insensitive")
	require.Equal(t, PreviewHidden, planPreview(".credentials"))
	require.Equal(t, PreviewHidden, planPreview(".env.local"))
	require.Equal(t, PreviewHidden, planPreview("server.pem"))
	require.Equal(t, PreviewText, planPreview("main.go"))
	require.Equal(t, PreviewText, planPreview(".gitignore"), "no extension is still a text candidate")
}

// The listing carries the classification so an image sequence can be built
// without opening a single file, and hides what the reader must not see.
func TestPreviewListCarriesKindAndHidesCredentials(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.png"), []byte{0x89, 'P', 'N', 'G'}, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "b.md"), []byte("# hi\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".credentials"), []byte("x"), 0o600))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)

	rec := previewListCall(t, h, "path=.")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body previewListView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	kinds := map[string]string{}
	for _, entry := range body.Entries {
		kinds[entry.Name] = entry.Kind
	}
	require.Equal(t, string(PreviewImage), kinds["a.png"])
	require.Equal(t, string(PreviewText), kinds["b.md"])
	require.NotContains(t, kinds, ".credentials")
}

// An image answers with its kind and no content: the bytes come from raw.
func TestPreviewClassifiesImagesWithoutReadingThem(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "pic.png"), []byte{0x89, 'P', 'N', 'G', 0x00}, 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)

	body := decodePreview(t, previewCall(t, h, "path=pic.png"))
	require.Equal(t, string(PreviewImage), body.Kind)
	require.Empty(t, body.Content)
}

// Formatting is a view: the value spelling must survive it byte for byte, or the
// page shows a different file than the one on disk.
func TestFormatPreviewKeepsValuesExact(t *testing.T) {
	raw := []byte(`{"big":1234567890123456789,"ratio":0.1,"order":["b","a"],"nested":{"k":"v"}}`)
	laid, ok := formatPreview("config.json", raw)
	require.True(t, ok)
	require.Contains(t, laid.Content, "1234567890123456789", "a number must not be re-rendered")
	require.Contains(t, laid.Content, "\"ratio\": 0.1")
	require.Less(t, strings.Index(laid.Content, "\"b\""), strings.Index(laid.Content, "\"a\""),
		"array order is the file's, not the formatter's")
	require.Equal(t, 1, laid.SourceLines)
	require.Greater(t, laid.LineCount, 1)
}

// A config tree with comments is common; guessing at a repair would show
// something the file does not say.
func TestFormatPreviewRefusesJSONWithComments(t *testing.T) {
	laid, ok := formatPreview("settings.json", []byte("{\n  // note\n  \"a\": 1\n}\n"))
	require.False(t, ok)
	require.Contains(t, laid.Reason, "JSON")
}

func TestFormatPreviewLaysOutGo(t *testing.T) {
	laid, ok := formatPreview("main.go", []byte("package main\nfunc  main( ){\nprintln( 1 )\n}\n"))
	require.True(t, ok)
	require.Contains(t, laid.Content, "func main() {")
	require.False(t, previewFormattable("notes.md"))
}

// Asking for a layout of a minified file gets whole-file output with its own
// line numbers, and says how many lines the file itself has.
func TestPreviewFormatsJSONOnRequest(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "min.json"),
		[]byte(`{"a":1,"b":[2,3]}`), 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)

	raw := decodePreview(t, previewCall(t, h, "path=min.json"))
	require.Equal(t, 1, raw.TotalLines)
	require.True(t, raw.FormatAvailable)

	laid := decodePreview(t, previewCall(t, h, "path=min.json&format=1"))
	require.True(t, laid.Formatted)
	require.Equal(t, 1, laid.SourceLines)
	require.Greater(t, laid.TotalLines, 1)
	require.Contains(t, laid.Content, "  \"a\": 1")
}

func TestPreviewReadableNamesTheDocumentsWithAReadingLayout(t *testing.T) {
	for _, name := range []string{"docs/note.md", "README.MARKDOWN", "page.html", "page.htm", "diagram.svg"} {
		require.True(t, previewReadable(name), name+" has a reading layout")
	}
	for _, name := range []string{"main.go", "config.json", "notes.txt", "shot.png"} {
		require.False(t, previewReadable(name), name+" has no reading layout")
	}
}

// Reading mode answers the whole document instead of the source window: a page
// cut at 400 lines would render as if the document ended there.
func TestPreviewReadingReturnsTheWholeDocument(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("段落\n", 1200)
	require.NoError(t, os.WriteFile(filepath.Join(root, "note.md"), []byte(long), 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)

	source := decodePreview(t, previewCall(t, h, "path=note.md"))
	require.True(t, source.ReadAvailable)
	require.False(t, source.Reading)
	require.Equal(t, previewDefaultLines, source.LineEnd)

	read := decodePreview(t, previewCall(t, h, "path=note.md&mode=read"))
	require.True(t, read.Reading)
	require.Equal(t, 1200, read.TotalLines)
	require.Equal(t, 1200, read.LineEnd)
	require.False(t, read.Truncated)
	require.Equal(t, long, read.Content)
}

// A reading layout needs the whole file, so an oversized document says why the
// layout is not offered and answers the ordinary source window instead of a
// capped whole-file page.
func TestPreviewReadingRefusesOversizeDocuments(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat(strings.Repeat("x", 2048)+"\n", 1100)
	require.Greater(t, len(big), previewFormatMaxBytes)
	require.NoError(t, os.WriteFile(filepath.Join(root, "big.html"), []byte(big), 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	h := &Handler{}
	h.SetWorkspace(ws)

	body := decodePreview(t, previewCall(t, h, "path=big.html&mode=read"))
	require.False(t, body.Reading)
	require.True(t, body.ReadAvailable)
	require.Contains(t, body.ReadError, "2 MiB")
	require.Equal(t, 1, body.LineStart)
	require.Equal(t, 1100, body.TotalLines)
	require.Less(t, body.LineEnd, body.TotalLines)
	require.True(t, body.Truncated)
}

// The mode parameter only means something where a reading layout exists.
func TestPreviewReadingIsIgnoredForOtherFiles(t *testing.T) {
	h := previewTestHandler(t)
	body := decodePreview(t, previewCall(t, h, "path=docs/note.md&mode=read"))
	require.True(t, body.Reading, "markdown accepts the mode")

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "note.txt"), []byte("plain\n"), 0o644))
	ws, err := workspace.NewLocalWithReadRoots(root, nil)
	require.NoError(t, err)
	plain := &Handler{}
	plain.SetWorkspace(ws)
	body = decodePreview(t, previewCall(t, plain, "path=note.txt&mode=read"))
	require.False(t, body.Reading)
	require.False(t, body.ReadAvailable)
	require.Empty(t, body.ReadError)
}
