package view

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/heron-ai/heron-engine/internal/workspace"
)

// The panel shows a file the way a reader would look at it: a window of lines
// with the real position in the file beside them. Reading a whole log into the
// browser to show the top of it would only move the cost, so the window is
// bounded here and the answer says where it stopped.
const (
	previewDefaultLines = 400
	// previewMaxBytes bounds those 400 lines when they are long: minified JSON
	// and single-line logs are both one line and several megabytes.
	previewMaxBytes = 128 * 1024
	// previewReadMode is the mode query value that asks for a reading layout
	// instead of the source window.
	previewReadMode = "read"
)

type previewView struct {
	Path string `json:"path"`
	// Kind is the server's answer to "what can be done with this": text,
	// binary or image. The page looks up a viewer by this and never guesses.
	Kind       string `json:"kind"`
	Content    string `json:"content"`
	LineStart  int    `json:"line_start"`
	LineEnd    int    `json:"line_end"`
	TotalLines int    `json:"total_lines"`
	TotalBytes int    `json:"total_bytes"`
	Truncated  bool   `json:"truncated"`
	// Formatted marks an answer laid out for reading. The line numbers describe
	// that layout, so SourceLines repeats how many lines the file actually has.
	Formatted       bool   `json:"formatted,omitempty"`
	FormatAvailable bool   `json:"format_available,omitempty"`
	FormatError     string `json:"format_error,omitempty"`
	SourceLines     int    `json:"source_lines,omitempty"`
	// Reading marks an answer the page lays out as a document instead of
	// showing the source: markdown rendered, html and svg drawn in a sandboxed
	// frame. ReadAvailable says the page can offer that layout for this file.
	Reading       bool   `json:"reading,omitempty"`
	ReadAvailable bool   `json:"read_available,omitempty"`
	ReadError     string `json:"read_error,omitempty"`
	// Binary marks an answer that is not text. The content is empty then: the
	// page has nothing to lay out, and sending the bytes would only reach the
	// browser as replacement glyphs.
	Binary bool `json:"binary,omitempty"`
}

// previewDeniedNames are files a workspace read may open but a page must not:
// credential material that a screenshot, a shared link or a shoulder would leak.
// The list is about names, not content, and it is deliberately short — everything
// else the file tools may read stays readable, because a panel that hides files
// silently is worse than one that refuses with a reason.
var previewDeniedNames = map[string]bool{
	".credentials": true,
	".env":         true,
	".netrc":       true,
	".npmrc":       true,
	"id_rsa":       true,
	"id_ed25519":   true,
	"id_ecdsa":     true,
}

func previewDenied(path string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	if previewDeniedNames[base] {
		return true
	}
	if strings.HasPrefix(base, ".env.") {
		return true
	}
	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx":
		return true
	}
	return false
}

// SetWorkspace wires the backend the preview panel reads through. Without one
// the panel answers 503 instead of opening files on its own: resolution,
// read roots and symlink rules belong to the workspace, and a second opinion
// here would drift from the one the tools use.
func (h *Handler) SetWorkspace(ws workspace.Workspace) {
	if h == nil {
		return
	}
	h.workspace = ws
}

// HandlePreview returns one window of one file.
func (h *Handler) HandlePreview(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.workspace == nil {
		http.Error(w, "file preview is not configured", http.StatusServiceUnavailable)
		return
	}
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if planPreview(path) == PreviewHidden {
		// Absent, not forbidden: a distinct refusal confirms the file exists.
		http.NotFound(w, r)
		return
	}
	start := atoiDefault(r.URL.Query().Get("line_start"), 1)
	if start < 1 {
		start = 1
	}
	end := atoiDefault(r.URL.Query().Get("line_end"), 0)
	if end < 0 {
		end = 0
	}
	if end == 0 {
		end = start + previewDefaultLines - 1
	}

	if planPreview(path) == PreviewImage {
		// The bytes are fetched by the image viewer through raw; reading them
		// here only to discard them would cost a megabyte per open.
		writeJSON(w, previewView{Path: path, Kind: string(PreviewImage)})
		return
	}

	formattable := previewFormattable(path)
	wantFormat := formattable && atoiDefault(r.URL.Query().Get("format"), 0) == 1
	readable := previewReadable(path)
	wantRead := readable && strings.TrimSpace(r.URL.Query().Get("mode")) == previewReadMode
	request := workspace.ReadRequest{
		Path:      path,
		LineStart: start,
		LineEnd:   end,
		MaxBytes:  previewMaxBytes,
	}
	if wantFormat || wantRead {
		// A layout needs the whole document: a window that stops mid-object is
		// not JSON, half a function is not Go, and half a page renders as if
		// the document ended there.
		request.LineStart, request.LineEnd, request.MaxBytes = 1, 0, previewFormatMaxBytes
	}
	result, err := h.workspace.Read(r.Context(), request)
	if err != nil {
		// The workspace reports a denied path as absent, so one status covers
		// both "no such file" and "not yours to read" — a distinct refusal
		// would confirm the file exists.
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if readable && wantRead && result.TotalBytes > previewFormatMaxBytes {
		// The reading layout is not offered above the size cap, so the answer
		// goes back to the ordinary source window: a source view cut at the
		// whole-file cap would paginate from a 2 MiB first page.
		request.LineStart, request.LineEnd, request.MaxBytes = start, end, previewMaxBytes
		result, err = h.workspace.Read(r.Context(), request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
	}

	answer := previewView{
		Path:       path,
		Kind:       string(PreviewText),
		Content:    result.Content,
		LineStart:  result.LineStart,
		LineEnd:    result.LineEnd,
		TotalLines: result.TotalLines,
		TotalBytes: result.TotalBytes,
		// Two ways the answer can be partial: the window stopped before the
		// end of the file, or the byte cap cut a window that had long lines.
		Truncated: result.Truncated || result.LineEnd < result.TotalLines,
	}
	if !isTextContent(result.Content) {
		answer.Content = ""
		answer.Binary = true
		answer.Kind = string(PreviewBinary)
	}
	answer.FormatAvailable = formattable
	if wantFormat {
		switch {
		case result.TotalBytes > previewFormatMaxBytes:
			answer.FormatError = "文件超过 2 MiB，未格式化"
		default:
			laid, ok := formatPreview(path, []byte(result.Content))
			if !ok {
				answer.FormatError = laid.Reason
				break
			}
			answer.Content = laid.Content
			answer.Formatted = true
			answer.SourceLines = laid.SourceLines
			answer.LineStart = 1
			answer.LineEnd = laid.LineCount
			answer.TotalLines = laid.LineCount
			answer.Truncated = laid.Truncated
		}
	}
	if readable && !answer.Binary {
		answer.ReadAvailable = true
		if wantRead {
			if result.TotalBytes > previewFormatMaxBytes {
				answer.ReadError = "文件超过 2 MiB，未进入阅读模式"
			} else {
				answer.Reading = true
				answer.LineStart = 1
				answer.LineEnd = result.TotalLines
				answer.Truncated = false
			}
		}
	}
	writeJSON(w, answer)
}

// isTextContent is a cheap answer to "can this be laid out as lines": a NUL byte
// in the window means a binary format, and invalid UTF-8 would arrive in the
// browser as replacement glyphs anyway.
func isTextContent(content string) bool {
	if strings.IndexByte(content, 0) >= 0 {
		return false
	}
	return len(content) == 0 || strings.ToValidUTF8(content, "") == content
}

func atoiDefault(raw string, fallback int) int {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return value
}
