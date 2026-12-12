package view

import (
	"context"
	"sync"

	"github.com/heron-ai/heron-engine/internal/eval"
)

// recordCache keeps the derived view of a session between requests.
//
// The event log is replayed incrementally by the storage layer, so the remaining
// cost of a second request is the derivation: the graph, the turns, the header
// totals. That work is a function of the timeline alone, and the session's last
// sequence number is what tells the two apart — a cache entry keyed on it is
// valid until the next event is appended.
//
// The entries are shared by concurrent requests, so callers must treat the
// returned facts as read-only. maxKeep bounds how many sessions stay resident:
// a conversation the reader is not looking at is re-derived on return, which is
// the cheap half of the work.
type recordCache struct {
	mu      sync.Mutex
	maxKeep int
	entries map[string]recordCacheEntry
	order   []string
}

type recordCacheEntry struct {
	facts   *eval.SessionFacts
	lastSeq int64
}

func newRecordCache() *recordCache {
	return &recordCache{
		maxKeep: 8,
		entries: make(map[string]recordCacheEntry, 8),
	}
}

// get returns the cached facts when they describe the session at lastSeq.
func (c *recordCache) get(sessionID string, lastSeq int64) (*eval.SessionFacts, bool) {
	if c == nil || sessionID == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[sessionID]
	if !ok || entry.lastSeq != lastSeq {
		return nil, false
	}
	return entry.facts, true
}

func (c *recordCache) put(sessionID string, facts *eval.SessionFacts, lastSeq int64) {
	if c == nil || sessionID == "" || facts == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, seen := c.entries[sessionID]; !seen {
		c.order = append(c.order, sessionID)
	}
	c.entries[sessionID] = recordCacheEntry{facts: facts, lastSeq: lastSeq}
	for len(c.order) > c.maxKeep {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
}

// sessionFacts loads one session's derived view, replaying only what was
// appended since the last request and re-deriving only when something was.
func (h *Handler) sessionFacts(ctx context.Context, sessionID string) (*eval.SessionFacts, error) {
	replay, err := h.sessions.Replay(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if facts, ok := h.records.get(sessionID, replay.LastSeq); ok {
		return facts, nil
	}
	facts, err := eval.NewObserver(eval.NewFileFactSource(h.files)).ObserveEvents(ctx, sessionID, replay.Events)
	if err != nil {
		return nil, err
	}
	h.records.put(sessionID, facts, replay.LastSeq)
	return facts, nil
}
