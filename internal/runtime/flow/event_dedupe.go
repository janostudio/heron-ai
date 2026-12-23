package flow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// consumedEventsPath is the idempotency log for external events, relative to
// the workspace root. One line per consumed (source, event_id).
const consumedEventsPath = ".agents/data/events/consumed.jsonl"

// eventRetention is how long a consumed record is kept. A provider's redelivery
// window is days at most; keeping more only grows the file.
const eventRetention = 7 * 24 * time.Hour

// EventDedupe remembers which external events were consumed. It lives in the
// flow package as an interface because the log is a workspace file and the
// runtime has no workspace root: the app layer injects a store.
type EventDedupe interface {
	// Seen reports whether (source, eventID) was already consumed.
	Seen(ctx context.Context, source, eventID string) (bool, error)
	// Mark records (source, eventID) as consumed.
	Mark(ctx context.Context, source, eventID, sessionID, turnID string) error
}

// consumedEvent is one line of consumed.jsonl.
type consumedEvent struct {
	Source    string    `json:"source"`
	EventID   string    `json:"event_id"`
	SessionID string    `json:"session_id,omitempty"`
	TurnID    string    `json:"turn_id,omitempty"`
	At        time.Time `json:"at"`
}

// FileEventDedupe is the FileStore-backed EventDedupe.
//
// Claiming is serialised by an in-process mutex plus the loaded index; a
// second process sharing the same workspace could still claim the same event
// twice, which is why the design leaves at-most-once across processes out of
// scope for a single-process server.
//
// The same single-writer assumption covers the retention rewrite in load(): the
// file is rewritten in place once per process start, so a deployment that runs
// two servers over one workspace would race that rewrite against the other's
// append and could lose a row. One workspace, one process.
type FileEventDedupe struct {
	files storage.FileStore
	now   func() time.Time

	mu     sync.Mutex
	loaded bool
	seen   map[string]time.Time
}

// NewFileEventDedupe returns a dedupe backed by path under files.
func NewFileEventDedupe(files storage.FileStore) *FileEventDedupe {
	return &FileEventDedupe{files: files, now: time.Now}
}

func eventKey(source, eventID string) string {
	return source + "\x00" + eventID
}

// load reads the log once and drops rows past the retention window.
func (d *FileEventDedupe) load() error {
	if d.loaded {
		return nil
	}
	d.seen = make(map[string]time.Time)
	data, err := d.files.Read(consumedEventsPath)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			d.loaded = true
			return nil
		}
		return err
	}
	cutoff := d.now().Add(-eventRetention)
	var kept []string
	dropped := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row consumedEvent
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		if row.Source == "" || row.EventID == "" {
			continue
		}
		if !row.At.IsZero() && row.At.Before(cutoff) {
			dropped++
			continue
		}
		kept = append(kept, line)
		d.seen[eventKey(row.Source, row.EventID)] = row.At
	}
	// Expired rows are dropped from the file once, at the first load of a
	// process: Mark only appends, so without this the log grows without bound.
	// A failed rewrite keeps the in-memory index (the rows are already gone from
	// it) and the next process start tries again.
	if dropped > 0 {
		compacted := ""
		if len(kept) > 0 {
			compacted = strings.Join(kept, "\n") + "\n"
		}
		_ = d.files.Write(consumedEventsPath, []byte(compacted))
	}
	d.loaded = true
	return nil
}

// Seen reports whether the event was already consumed.
func (d *FileEventDedupe) Seen(_ context.Context, source, eventID string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.load(); err != nil {
		return false, err
	}
	_, ok := d.seen[eventKey(source, eventID)]
	return ok, nil
}

// Mark appends the event to the consumed log and remembers it in memory.
func (d *FileEventDedupe) Mark(_ context.Context, source, eventID, sessionID, turnID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.load(); err != nil {
		return err
	}
	row := consumedEvent{
		Source:    source,
		EventID:   eventID,
		SessionID: sessionID,
		TurnID:    turnID,
		At:        d.now().UTC(),
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := d.files.Append(consumedEventsPath, data); err != nil {
		return err
	}
	d.seen[eventKey(source, eventID)] = row.At
	return nil
}
