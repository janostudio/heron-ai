package view

import (
	"context"
	"strings"
	"sync"
	"weak"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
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
// returned facts as read-only. Two limits bound what stays resident: maxKeep
// bounds how many sessions stay cached, and the memory budget bounds their
// decoded bytes together with the storage replays. Least recently used entries
// go first.
//
// A cached entry does not hold the event timeline: eval.SessionFacts.Events is
// left empty in the cache and refilled with a shallow copy on read, so evicting
// an entry releases its timeline instead of pinning it.
type recordCache struct {
	mu       sync.Mutex
	maxKeep  int
	entries  map[string]recordCacheEntry
	order    []string // least recently used first
	budget   *storage.MemoryBudget
	unlisten func()
}

type recordCacheEntry struct {
	facts   *eval.SessionFacts
	lastSeq int64
}

const recordBudgetKeyPrefix = "record:"

func newRecordCache() *recordCache {
	return newRecordCacheWithBudget(storage.DefaultMemoryBudget())
}

// newRecordCacheWithBudget builds a cache charged to an explicit budget, for
// callers (tests, shared pools) that want to bound it independently.
func newRecordCacheWithBudget(budget *storage.MemoryBudget) *recordCache {
	cache := &recordCache{
		maxKeep: 8,
		entries: make(map[string]recordCacheEntry, 8),
		budget:  budget,
	}
	if budget != nil {
		weakCache := weak.Make(cache)
		cache.unlisten = budget.AddEvictListener(func(key string) {
			sessionID, ok := strings.CutPrefix(key, recordBudgetKeyPrefix)
			if !ok {
				return
			}
			// The budget outlives the handlers that built caches over it, so the
			// listener holds no strong reference: a cache that is gone is skipped
			// rather than pinned by the budget.
			owner := weakCache.Value()
			if owner == nil {
				return
			}
			owner.remove(sessionID)
		})
	}
	return cache
}

// close drops the cached derivations, gives their charges back and removes the
// budget listener. A cache whose owning handler is done would otherwise leave
// its listener in the process-wide budget for the rest of the run.
func (c *recordCache) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	ids := make([]string, 0, len(c.entries))
	for sessionID := range c.entries {
		ids = append(ids, sessionID)
	}
	c.entries = make(map[string]recordCacheEntry, c.maxKeep)
	c.order = nil
	budget := c.budget
	unlisten := c.unlisten
	c.unlisten = nil
	c.mu.Unlock()
	if unlisten != nil {
		unlisten()
	}
	if budget != nil {
		for _, sessionID := range ids {
			budget.Evict(recordBudgetKeyPrefix + sessionID)
		}
	}
}

// sessionStatus asks the runtime for the session's live status through the
// cheap query when it offers one, and falls back to Status for runtimes that
// only implement the base interface.
func (h *Handler) sessionStatus(ctx context.Context, sessionID string) (types.FlowSession, error) {
	if reader, ok := h.runtime.(types.SessionStatusRuntime); ok {
		return reader.SessionStatus(ctx, sessionID)
	}
	return h.runtime.Status(ctx, sessionID)
}

// get returns the cached facts when they describe the session at lastSeq. The
// returned pointer is the cached entry, so read it through withEvents.
func (c *recordCache) get(sessionID string, lastSeq int64) (*eval.SessionFacts, bool) {
	if c == nil || sessionID == "" {
		return nil, false
	}
	c.mu.Lock()
	entry, ok := c.entries[sessionID]
	if !ok || entry.lastSeq != lastSeq {
		c.mu.Unlock()
		return nil, false
	}
	c.markUsedLocked(sessionID)
	c.mu.Unlock()
	if c.budget != nil {
		c.budget.Touch(recordBudgetKeyPrefix + sessionID)
	}
	return entry.facts, true
}

// put stores facts at lastSeq, charging size bytes to the budget. The stored
// copy drops Events so the entry cannot pin the timeline.
func (c *recordCache) put(sessionID string, facts *eval.SessionFacts, lastSeq int64, size int64) {
	if c == nil || sessionID == "" || facts == nil {
		return
	}
	stored := *facts
	stored.Events = nil
	if size > 0 && c.budget != nil && !c.budget.Register(recordBudgetKeyPrefix+sessionID, size) {
		// Larger than the whole budget: the entry cannot be kept.
		c.budget.Evict(recordBudgetKeyPrefix + sessionID)
		c.remove(sessionID)
		return
	}
	c.mu.Lock()
	if _, seen := c.entries[sessionID]; seen {
		c.markUsedLocked(sessionID)
	} else {
		c.order = append(c.order, sessionID)
	}
	c.entries[sessionID] = recordCacheEntry{facts: &stored, lastSeq: lastSeq}
	var dropped []string
	for len(c.order) > c.maxKeep {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
		dropped = append(dropped, oldest)
	}
	c.mu.Unlock()
	if c.budget != nil {
		for _, id := range dropped {
			c.budget.Evict(recordBudgetKeyPrefix + id)
		}
	}
}

// remove drops one entry if present.
func (c *recordCache) remove(sessionID string) {
	if c == nil || sessionID == "" {
		return
	}
	c.mu.Lock()
	if _, ok := c.entries[sessionID]; ok {
		delete(c.entries, sessionID)
		c.removeOrderLocked(sessionID)
	}
	c.mu.Unlock()
}

// markUsedLocked moves sessionID to the back of the recency order.
func (c *recordCache) markUsedLocked(sessionID string) {
	c.removeOrderLocked(sessionID)
	c.order = append(c.order, sessionID)
}

func (c *recordCache) removeOrderLocked(sessionID string) {
	for index, id := range c.order {
		if id == sessionID {
			c.order = append(c.order[:index], c.order[index+1:]...)
			return
		}
	}
}

// withEvents returns a shallow copy of the cached facts carrying events: the
// cache keeps its own copy without a timeline.
func withEvents(facts *eval.SessionFacts, events []storage.SessionEvent) *eval.SessionFacts {
	if facts == nil {
		return nil
	}
	out := *facts
	out.Events = events
	return &out
}

// factSource returns the handler's one fact source. Building one per request
// gave every request a fresh JSONLSessionWriter, and its replay cache was
// neither reusable nor charged to the memory budget.
func (h *Handler) factSource() *eval.FileFactSource {
	h.factsOnce.Do(func() {
		var budget *storage.MemoryBudget
		if h.records != nil {
			budget = h.records.budget
		}
		h.factSourceInstance = eval.NewFileFactSourceWithBudget(h.files, budget)
	})
	return h.factSourceInstance
}

// sessionFacts loads one session's derived view, replaying only what was
// appended since the last request and re-deriving only when something was.
func (h *Handler) sessionFacts(ctx context.Context, sessionID string) (*eval.SessionFacts, error) {
	replay, err := h.sessions.Replay(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if facts, ok := h.records.get(sessionID, replay.LastSeq); ok {
		return withEvents(facts, replay.Events), nil
	}
	facts, err := eval.NewObserver(h.factSource()).ObserveEvents(ctx, sessionID, replay.Events)
	if err != nil {
		return nil, err
	}
	h.records.put(sessionID, facts, replay.LastSeq, storage.EstimateEventsBytes(replay.Events))
	return facts, nil
}
