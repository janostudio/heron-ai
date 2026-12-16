package view

import (
	"path/filepath"
	"strings"
)

// PreviewKind is what the panel can do with a file. The server answers it, and
// the page only looks up a viewer: a viewer that guessed from the name would
// disagree with the bytes the server is willing to send, and two answers to
// "can this be shown" is one too many.
type PreviewKind string

const (
	PreviewText   PreviewKind = "text"
	PreviewImage  PreviewKind = "image"
	PreviewBinary PreviewKind = "binary"
	PreviewHidden PreviewKind = "hidden"
)

// previewImageExt is what the image viewer can render. Formats the browser does
// not decode everywhere (avif, heic) are still classified as images: the viewer
// falls back to a download link instead of pretending they are text.
var previewImageExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true, ".ico": true, ".avif": true, ".heic": true,
}

// previewTextExt is a hint for the highlighter. It is not the decision: a file
// with no extension at all is still text, and the read path settles it by
// looking at the bytes.
var previewTextExt = map[string]bool{
	".go": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true,
	".json": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".env": true,
	".md": true, ".markdown": true, ".txt": true, ".log": true, ".csv": true, ".tsv": true,
	".css": true, ".scss": true, ".html": true, ".htm": true, ".xml": true, ".svg": true,
	".py": true, ".rb": true, ".sh": true, ".bash": true, ".zsh": true, ".ps1": true,
	".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".java": true,
	".rs": true, ".kt": true, ".swift": true, ".php": true, ".sql": true,
	".proto": true, ".graphql": true, ".vue": true, ".dockerfile": true, ".make": true,
}

// previewReadable answers whether the panel has a reading layout for this
// name: markdown rendered, html and svg drawn in a sandboxed frame. The rest
// of the file types read only as their source.
func previewReadable(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".html", ".htm", ".svg":
		return true
	}
	return false
}

// planPreview classifies a file by name only. The read path refines the answer
// with the bytes — a ".txt" full of NUL is binary — but the listing has to be
// able to say "this is an image" without opening every file in a directory.
func planPreview(name string) PreviewKind {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(name)))
	if base == "" || base == "." {
		return PreviewBinary
	}
	if base == ".git" || previewDenied(base) {
		return PreviewHidden
	}
	ext := filepath.Ext(base)
	if previewImageExt[ext] {
		return PreviewImage
	}
	if previewTextExt[ext] {
		return PreviewText
	}
	// No extension, or one nobody listed: still a text candidate. The bytes
	// decide, and a wrong guess costs one request, not a wrong rendering.
	return PreviewText
}
