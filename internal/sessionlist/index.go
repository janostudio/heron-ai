package sessionlist

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// IndexPath caches what each session directory summarized to, so a list request
// does not parse every transcript again. It is a build artifact: deleting it
// costs one full scan and nothing else.
//
// The key is the size of flow.jsonl. That log is append-only, so a size that has
// not moved means the events — and therefore the summary — cannot have changed.
// Time is not part of the key: a rewrite that kept the same size is not a thing
// this writer does, and trusting mtime would miss nothing but cost a stat per
// session on every request.
const IndexPath = ".agents/data/sessions-index.json"

const indexVersion = 2

// indexMu serializes the read-modify-write of the index. A list is cheap once
// the index is warm, so serializing it costs far less than two requests racing
// to write the same file.
var indexMu sync.Mutex

type indexEntry struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Turns     int       `json:"turns"`
	Tokens    int64     `json:"tokens"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	Archived  bool      `json:"archived"`
	FlowSize  int64     `json:"flow_size"`
	LatestSeq int64     `json:"latest_seq"`
	Source    string    `json:"source,omitempty"`
	SourceRef string    `json:"source_ref,omitempty"`
}

type indexDoc struct {
	Version  int          `json:"version"`
	Sessions []indexEntry `json:"sessions"`
}

func (e indexEntry) session() Session {
	return Session{
		ID:        e.ID,
		Title:     e.Title,
		Turns:     e.Turns,
		Tokens:    e.Tokens,
		UpdatedAt: e.UpdatedAt,
		State:     SessionState(e.State),
		Archived:  e.Archived,
		LatestSeq: e.LatestSeq,
		Source:    e.Source,
		SourceRef: e.SourceRef,
	}
}

func entryOf(session Session, flowSize int64) indexEntry {
	return indexEntry{
		ID:        session.ID,
		Title:     session.Title,
		Turns:     session.Turns,
		Tokens:    session.Tokens,
		State:     string(session.State),
		UpdatedAt: session.UpdatedAt,
		Archived:  session.Archived,
		LatestSeq: session.LatestSeq,
		FlowSize:  flowSize,
		Source:    session.Source,
		SourceRef: session.SourceRef,
	}
}

// readIndex returns what the previous list wrote, keyed by session id. A missing
// or unreadable index is empty rather than an error: the worst it costs is the
// scan it was meant to save.
func readIndex(fs storage.FileStore) map[string]indexEntry {
	data, err := fs.Read(IndexPath)
	if err != nil {
		return nil
	}
	var doc indexDoc
	if json.Unmarshal(data, &doc) != nil || doc.Version != indexVersion {
		return nil
	}
	out := make(map[string]indexEntry, len(doc.Sessions))
	for _, entry := range doc.Sessions {
		out[entry.ID] = entry
	}
	return out
}

func writeIndex(fs storage.FileStore, entries []indexEntry) {
	data, err := json.Marshal(indexDoc{Version: indexVersion, Sessions: entries})
	if err != nil {
		return
	}
	_ = fs.Write(IndexPath, data)
}

// SetArchived records an archive change without re-reading the conversation.
// The archive endpoint calls it so the next list does not have to look at the
// directory to learn what it already knows.
func SetArchived(fs storage.FileStore, id string, archived bool) {
	indexMu.Lock()
	defer indexMu.Unlock()

	cached := readIndex(fs)
	entry, ok := cached[id]
	if !ok || entry.Archived == archived {
		return
	}
	entry.Archived = archived
	entries := make([]indexEntry, 0, len(cached))
	for key, existing := range cached {
		if key == id {
			existing = entry
		}
		entries = append(entries, existing)
	}
	writeIndex(fs, entries)
}
