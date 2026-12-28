package view

import (
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type previewRoot struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type previewEntry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size,omitempty"`
	// Kind lets the list build an image sequence without opening anything.
	Kind string `json:"kind,omitempty"`
}

type previewListView struct {
	Path    string         `json:"path"`
	Entries []previewEntry `json:"entries"`
}

// previewRoots is what the panel may browse: the workspace itself, plus the
// directories the deployment already granted to the file tools. They are the
// same read roots, not a second list — a tree the panel can walk but a tool
// cannot would be a permission the deployment never agreed to.
func (h *Handler) previewRoots() []previewRoot {
	roots := []previewRoot{{Name: "workspace", Path: "."}}
	if h.definitions == nil {
		return roots
	}
	snapshot := h.definitions.Snapshot()
	if snapshot == nil || snapshot.Workspace == nil {
		return roots
	}
	candidates := append(append([]string(nil), snapshot.Workspace.ReadRoots...), snapshot.Workspace.WriteRoots...)
	for _, candidate := range candidates {
		cleaned := strings.TrimSpace(candidate)
		if cleaned == "" {
			continue
		}
		name := filepath.Base(filepath.Clean(cleaned))
		if name == "." || name == string(filepath.Separator) {
			name = cleaned
		}
		roots = append(roots, previewRoot{Name: name, Path: cleaned})
	}
	return roots
}

// HandlePreviewRoots names the places the panel can start from. A panel that
// only accepts typed paths is unusable in practice: nobody remembers the shape
// of a tree they have not walked.
func (h *Handler) HandlePreviewRoots(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		http.Error(w, "file preview is not configured", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]any{"roots": h.previewRoots()})
}

// previewJoinPath spells a child the way the read path expects: relative inside
// the workspace, absolute inside a granted read root.
func previewJoinPath(dir, name string) string {
	if filepath.IsAbs(dir) {
		return filepath.Join(dir, name)
	}
	if dir == "." || dir == "" {
		return name
	}
	return filepath.ToSlash(filepath.Join(dir, name))
}

// HandlePreviewList answers one directory. Resolution goes through the
// workspace, so the listing is bounded by the same rules as a read; the walk
// itself is local-only, and a remote backend says so instead of pretending.
func (h *Handler) HandlePreviewList(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.workspace == nil {
		http.Error(w, "file preview is not configured", http.StatusServiceUnavailable)
		return
	}
	if h.workspace.IsRemote() {
		http.Error(w, "listing is not available on a remote workspace", http.StatusNotImplemented)
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("path"))
	if dir == "" {
		dir = "."
	}
	if planPreview(dir) == PreviewHidden {
		http.NotFound(w, r)
		return
	}
	full, relative, err := h.workspace.ResolvePathForTool(dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	answer := previewListView{Path: relative, Entries: make([]previewEntry, 0, len(entries))}
	for _, entry := range entries {
		child := previewJoinPath(relative, entry.Name())
		if planPreview(child) == PreviewHidden {
			continue
		}
		item := previewEntry{Name: entry.Name(), Dir: entry.IsDir()}
		if info, infoErr := entry.Info(); infoErr == nil && !item.Dir {
			item.Size = info.Size()
			item.Kind = string(planPreview(entry.Name()))
		}
		answer.Entries = append(answer.Entries, item)
	}
	// Directories first, then by name: the tree is for finding things, and a
	// mixed list makes the shape of a directory harder to see than its content.
	sort.SliceStable(answer.Entries, func(i, j int) bool {
		if answer.Entries[i].Dir != answer.Entries[j].Dir {
			return answer.Entries[i].Dir
		}
		return strings.ToLower(answer.Entries[i].Name) < strings.ToLower(answer.Entries[j].Name)
	})
	writeJSON(w, answer)
}

// HandlePreviewRaw sends the bytes of one file as a download. It exists for the
// two cases the text window cannot serve: an image, and a file the reader wants
// on disk. Resolution and the credential refusal are the same as a read; only
// the transfer differs.
func (h *Handler) HandlePreviewRaw(w http.ResponseWriter, r *http.Request) {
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
		http.NotFound(w, r)
		return
	}
	if h.workspace.IsRemote() {
		http.Error(w, "download is not available on a remote workspace", http.StatusNotImplemented)
		return
	}
	full, _, err := h.workspace.ResolvePathForTool(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		http.Error(w, "not a file", http.StatusNotFound)
		return
	}
	file, err := os.Open(full)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer func() { _ = file.Close() }()

	name := filepath.Base(path)
	contentType := mime.TypeByExtension(filepath.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	_, _ = io.Copy(w, file)
}
