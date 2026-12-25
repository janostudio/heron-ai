package storage

import "sync"

// DefaultMemoryBudgetBytes is the decoded-byte budget the process grants to
// its in-memory caches (session replays and derived record views) together.
const DefaultMemoryBudgetBytes int64 = 256 << 20

// MemoryBudget caps the decoded bytes held across several in-process caches.
//
// Each cache charges its entries here instead of enforcing its own limit, so
// the total stays bounded even when several caches hold different views of the
// same sessions. Entries are evicted least-recently-used first; the owner of an
// evicted key learns about it through an evict listener and must drop it.
//
// All methods are safe for concurrent use. Listeners run outside the budget
// lock, so a listener may call back into the budget.
type MemoryBudget struct {
	mu             sync.Mutex
	limit          int64
	used           int64
	charges        map[string]int64
	order          []string // least recently used first
	listener       map[int]func(key string)
	nextListenerID int
}

// defaultBudget is the process-wide budget every session cache charges to, so
// the storage replays and the derived record views share one 256MB limit
// instead of each keeping its own.
var defaultBudget = NewMemoryBudget(DefaultMemoryBudgetBytes)

// DefaultMemoryBudget returns the process-wide shared budget.
func DefaultMemoryBudget() *MemoryBudget {
	return defaultBudget
}

// NewMemoryBudget returns a budget capped at limit decoded bytes.
func NewMemoryBudget(limit int64) *MemoryBudget {
	return &MemoryBudget{
		limit:    limit,
		charges:  make(map[string]int64),
		listener: make(map[int]func(key string)),
	}
}

// Limit reports the cap in bytes.
func (b *MemoryBudget) Limit() int64 {
	if b == nil {
		return 0
	}
	return b.limit
}

// Used reports the bytes currently charged.
func (b *MemoryBudget) Used() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// AddEvictListener registers fn to be told the key of every entry evicted by
// the budget. It runs outside the budget lock. The returned function removes
// the listener again: a cache whose lifetime ends while the budget lives on
// would otherwise be kept alive by the listener.
func (b *MemoryBudget) AddEvictListener(fn func(key string)) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	b.mu.Lock()
	id := b.nextListenerID
	b.nextListenerID++
	b.listener[id] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.listener, id)
		b.mu.Unlock()
	}
}

// Register records key at bytes and makes it the most recently used entry,
// evicting least-recently-used entries until the total fits. When the entry is
// larger than the whole limit it cannot fit at all: any charge it had is
// dropped, its owner is told through the evict listeners, and the other
// entries stay charged — evicting them would only thrash the pool for an entry
// that cannot be kept either way.
func (b *MemoryBudget) Register(key string, bytes int64) bool {
	if b == nil || key == "" {
		return false
	}
	if bytes < 0 {
		bytes = 0
	}
	b.mu.Lock()
	if bytes > b.limit {
		if previous, known := b.charges[key]; known {
			delete(b.charges, key)
			b.used -= previous
			b.removeOrderLocked(key)
		}
		listeners := b.listenersLocked()
		b.mu.Unlock()
		notifyEvicted(listeners, []string{key})
		return false
	}
	previous, known := b.charges[key]
	if known {
		b.used -= previous
	}
	b.charges[key] = bytes
	b.used += bytes
	b.touchLocked(key)
	evicted := b.evictLocked()
	_, kept := b.charges[key]
	listeners := b.listenersLocked()
	b.mu.Unlock()
	notifyEvicted(listeners, evicted)
	return kept
}

// Adjust changes the charge of an existing key without changing its recency.
// It reports false when key was not registered, or when the new size no longer
// fits the whole limit: that charge is dropped and its owner told, and the
// other entries stay charged.
func (b *MemoryBudget) Adjust(key string, bytes int64) bool {
	if b == nil || key == "" {
		return false
	}
	if bytes < 0 {
		bytes = 0
	}
	b.mu.Lock()
	previous, known := b.charges[key]
	if !known {
		b.mu.Unlock()
		return false
	}
	if bytes > b.limit {
		delete(b.charges, key)
		b.used -= previous
		b.removeOrderLocked(key)
		listeners := b.listenersLocked()
		b.mu.Unlock()
		notifyEvicted(listeners, []string{key})
		return false
	}
	b.charges[key] = bytes
	b.used += bytes - previous
	evicted := b.evictLocked()
	_, kept := b.charges[key]
	listeners := b.listenersLocked()
	b.mu.Unlock()
	notifyEvicted(listeners, evicted)
	return kept
}

// Touch marks key as most recently used.
func (b *MemoryBudget) Touch(key string) {
	if b == nil || key == "" {
		return
	}
	b.mu.Lock()
	if _, known := b.charges[key]; known {
		b.touchLocked(key)
	}
	b.mu.Unlock()
}

// Evict drops key and returns the bytes that were released. The owners are
// told through the evict listeners, same as for a budget-driven eviction: a
// caller that drops a charge while the owner keeps its entry would leave the
// cache unbounded by the accounting it advertises.
func (b *MemoryBudget) Evict(key string) int64 {
	if b == nil || key == "" {
		return 0
	}
	b.mu.Lock()
	bytes, known := b.charges[key]
	if known {
		delete(b.charges, key)
		b.used -= bytes
		b.removeOrderLocked(key)
	}
	listeners := b.listenersLocked()
	b.mu.Unlock()
	if known {
		notifyEvicted(listeners, []string{key})
	}
	return bytes
}

// touchLocked moves key to the back of the recency order.
func (b *MemoryBudget) touchLocked(key string) {
	b.removeOrderLocked(key)
	b.order = append(b.order, key)
}

func (b *MemoryBudget) removeOrderLocked(key string) {
	for index, id := range b.order {
		if id == key {
			b.order = append(b.order[:index], b.order[index+1:]...)
			return
		}
	}
}

// evictLocked drops least-recently-used keys until the total fits, returning
// the keys it dropped. The entry just registered is the most recently used, so
// it is the last one considered.
func (b *MemoryBudget) evictLocked() []string {
	var evicted []string
	for b.used > b.limit && len(b.order) > 0 {
		victim := b.order[0]
		b.used -= b.charges[victim]
		delete(b.charges, victim)
		b.order = b.order[1:]
		evicted = append(evicted, victim)
	}
	return evicted
}

// listenersLocked copies the listener set into a slice. The caller holds b.mu
// and runs the callbacks after unlocking: iterating the map outside the lock
// would race with a concurrent AddEvictListener / unlisten, and calling a
// listener under the lock would deadlock a callback that calls back into the
// budget.
func (b *MemoryBudget) listenersLocked() []func(key string) {
	if len(b.listener) == 0 {
		return nil
	}
	out := make([]func(key string), 0, len(b.listener))
	for _, fn := range b.listener {
		out = append(out, fn)
	}
	return out
}

func notifyEvicted(listeners []func(key string), keys []string) {
	for _, key := range keys {
		for _, fn := range listeners {
			fn(key)
		}
	}
}

// EstimateEventsBytes returns a cheap estimate of the decoded in-memory size of
// events: the string contents of the payload plus a fixed per-event envelope
// cost. It walks the payload instead of marshaling it, because accounting must
// not cost as much as the decoding it bounds.
//
// The raw JSON kept for the large payload entries (team_result / call_result)
// is memory the event holds too, so it is charged the same way as the decoded
// map: each key's length plus its bytes. Without it the accounting sees only
// half of a replayed snapshot and the budget lets twice the limit stay resident.
func EstimateEventsBytes(events []SessionEvent) int64 {
	var total int64
	for _, event := range events {
		total += 96 + int64(len(event.Type))
		total += estimateValueBytes(event.Payload)
		total += estimateRawPayloadBytes(event.payloadRaw)
	}
	return total
}

// estimateRawPayloadBytes charges the retained raw JSON bytes of an event the
// same way estimateValueBytes charges a map[string]any: the key length plus
// the value bytes.
func estimateRawPayloadBytes(raw map[string][]byte) int64 {
	if len(raw) == 0 {
		return 0
	}
	var total int64
	for key, bytes := range raw {
		total += int64(len(key)) + int64(len(bytes))
	}
	return total
}

func estimateValueBytes(value any) int64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case string:
		return int64(len(typed))
	case []byte:
		return int64(len(typed))
	case map[string]any:
		var total int64
		for key, item := range typed {
			total += int64(len(key)) + estimateValueBytes(item)
		}
		return total
	case []any:
		var total int64
		for _, item := range typed {
			total += estimateValueBytes(item)
		}
		return total
	default:
		return 16
	}
}
