package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// EventLayer identifies which layer runtime produced an event, and therefore
// which per-layer jsonl file it is persisted to.
type EventLayer int

const (
	LayerFlow EventLayer = iota
	LayerTeam
	LayerAgent
)

// layerFile maps an EventLayer to its per-session jsonl file name.
func layerFile(layer EventLayer) string {
	switch layer {
	case LayerTeam:
		return "team.jsonl"
	case LayerAgent:
		return "agent.jsonl"
	default:
		return "flow.jsonl"
	}
}

// SessionEvent is the on-disk session event envelope: the common
// types.EventHeader plus the business Payload. A single type keeps
// Replay/Subscribe able to merge the three per-layer files into one
// globally-ordered timeline.
//
// payloadRaw carries the JSON a few large payload entries were decoded from.
// Payload stays map[string]any (its shape is used everywhere), but for the
// entries a reader decodes into a typed value the original bytes let it
// unmarshal once instead of re-encoding a multi-megabyte decoded map first.
// Only the keys in rawPayloadKeys are kept: the whole payload is not retained
// twice.
type SessionEvent struct {
	types.EventHeader
	Payload    map[string]any `json:"payload,omitempty"`
	payloadRaw map[string][]byte
}

// rawPayloadKeys are the payload entries a reader decodes into a typed struct.
// Keeping their source bytes saves a re-encode on every read; other entries
// are small and decoded straight from the map.
var rawPayloadKeys = []string{"team_result", "call_result"}

// RawPayload returns the JSON bytes the named payload entry was decoded from,
// when the event came from a JSONL replay. Events built in memory have none.
func (e SessionEvent) RawPayload(key string) ([]byte, bool) {
	raw, ok := e.payloadRaw[key]
	return raw, ok
}

// SessionReplay is the ordered event view reconstructed from the three layer
// files. The storage layer does not interpret business state; Runtime can fold
// Events into FlowSession/Turn state later.
type SessionReplay struct {
	SessionID string
	Events    []SessionEvent
	LastSeq   int64
	// Skipped counts lines that could not be decoded and were dropped. A
	// non-zero value means the log has a damaged line (a torn write, a manual
	// edit); the rest of the session stays readable and appendable.
	Skipped int
}

// SessionWriter appends ordered session events and replays them. Append routes
// each event to the per-layer file derived from the EventLayer, but allocates
// sequence numbers from one global counter per session so the three files can
// always be re-merged into a single monotonic timeline.
type SessionWriter interface {
	Append(ctx context.Context, sessionID string, layer EventLayer, event SessionEvent) (SessionEvent, error)
	Replay(ctx context.Context, sessionID string) (*SessionReplay, error)
	Subscribe(ctx context.Context, sessionID string, afterSeq int64) (<-chan SessionEvent, error)
}

// SessionEventEnvelope pairs an appended event with the session it belongs to.
// Changed marks a row update with no event behind it (the archive marker):
// readers recompute that row from disk when they see one.
type SessionEventEnvelope struct {
	SessionID string
	Event     SessionEvent
	Changed   bool
}

// SessionEventFeed exposes every appended session event as one stream, for
// readers that watch the whole workspace rather than a single session.
type SessionEventFeed interface {
	SubscribeAll(ctx context.Context) (<-chan SessionEventEnvelope, error)
}

// SessionChangeNotifier reports that a session's row changed outside the event
// log, so a workspace feed can tell its readers to look at it again.
type SessionChangeNotifier interface {
	NotifySessionChanged(sessionID string)
}

// JSONLSessionWriter is a single-writer implementation backed by the current
// FileStore. Per-session locks protect sequence allocation, replay and append
// ordering even when Team calls finish in parallel; mu guards only the maps
// holding per-session state, never disk reads or decoding.
type JSONLSessionWriter struct {
	fileStore    FileStore
	mu           sync.Mutex
	sessionLocks sync.Map // sessionID -> *sync.Mutex
	nextSeq      map[string]int64
	// replays is what makes a repeated read cheap: per session it keeps the
	// merged timeline and the byte offset each layer file was read up to, so a
	// request after the first one parses only what was appended since.
	replays map[string]*replayState
	// budget bounds the decoded bytes the cached replays hold; nil means no cap
	// beyond the caller's own lifetime of this writer. Charges are keyed
	// "replay:<writer>:<session>" so every writer, and every other cache,
	// shares one pool without overwriting each other's entries.
	budget       *MemoryBudget
	unlisten     func()
	id           int64
	subs         map[string]map[int]chan SessionEvent
	nextSubID    int
	allSubs      map[int]chan SessionEventEnvelope
	nextAllSubID int
	// blobs stores the payload bodies too large to inline (checkpoint messages).
	blobs *BlobStore
	// v2Format caches whether a session uses the v2 layout (blob references and
	// byte offset indexes). Entries absent from the map are re-read from the marker.
	formatMu sync.Mutex
	v2Format map[string]bool
}

// blobsStore returns the writer's blob store, created on first use.
func (w *JSONLSessionWriter) blobsStore() *BlobStore {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.blobs == nil {
		w.blobs = NewBlobStore(w.fileStore)
	}
	return w.blobs
}

// sessionV2 reports whether a session writes the v2 layout, reading the marker
// once and caching it.
func (w *JSONLSessionWriter) sessionV2(sessionID string) (bool, error) {
	w.formatMu.Lock()
	if w.v2Format == nil {
		w.v2Format = make(map[string]bool)
	}
	if v2, known := w.v2Format[sessionID]; known {
		w.formatMu.Unlock()
		return v2, nil
	}
	w.formatMu.Unlock()
	v2, err := ensureV2Format(w.fileStore, sessionID)
	if err != nil {
		return false, err
	}
	w.formatMu.Lock()
	w.v2Format[sessionID] = v2
	w.formatMu.Unlock()
	return v2, nil
}

// sessionLock serialises one session's append/replay/subscribe work. Callers
// hold it across disk reads and decoding; the shared mutex above is only taken
// around the maps, never around I/O, so one session's cold replay cannot stall
// another session.
func (w *JSONLSessionWriter) sessionLock(sessionID string) func() {
	value, _ := w.sessionLocks.LoadOrStore(sessionID, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

// NewJSONLSessionWriter builds a writer with no memory budget: its replay
// cache is not charged anywhere and no budget listener refers to it. A writer
// whose lifetime is one call (a transient fact source, a CLI read) must not
// attach itself to a budget the process keeps for the whole run.
func NewJSONLSessionWriter(fileStore FileStore) *JSONLSessionWriter {
	return &JSONLSessionWriter{
		fileStore: fileStore,
		nextSeq:   make(map[string]int64),
		subs:      make(map[string]map[int]chan SessionEvent),
		replays:   make(map[string]*replayState),
		allSubs:   make(map[int]chan SessionEventEnvelope),
		id:        nextWriterID.Add(1),
	}
}

// NewJSONLSessionWriterWithBudget is the bounded form: the cached replays are
// charged to budget and dropped when it evicts them.
func NewJSONLSessionWriterWithBudget(fileStore FileStore, budget *MemoryBudget) *JSONLSessionWriter {
	w := NewJSONLSessionWriter(fileStore)
	w.SetMemoryBudget(budget)
	return w
}

// SetMemoryBudget makes the writer charge its cached replays to budget and drop
// them when the budget evicts them. Nil leaves the writer unbounded and drops
// the previous listener.
//
// The eviction callback holds no strong reference to the writer: a budget
// outlives the writers that charge to it, so the listener resolves the writer
// through a weak pointer and a collected writer is simply skipped. Release
// unregisters the listener and releases the charges when the caller knows the
// writer's lifetime is over.
func (w *JSONLSessionWriter) SetMemoryBudget(budget *MemoryBudget) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.budget == budget {
		w.mu.Unlock()
		return
	}
	previous := w.budget
	previousUnlisten := w.unlisten
	w.budget = budget
	w.unlisten = nil
	// Cached replays carry the charge of the previous budget; dropping them
	// makes the next read charge the current one from scratch.
	w.replays = make(map[string]*replayState)
	w.mu.Unlock()
	if previousUnlisten != nil {
		previousUnlisten()
	}
	if previous != nil {
		previous.dropPrefix(fmt.Sprintf("%s%d:", replayBudgetKeyPrefix, w.id))
	}
	if budget == nil {
		return
	}
	prefix := fmt.Sprintf("%s%d:", replayBudgetKeyPrefix, w.id)
	weakWriter := weak.Make(w)
	unlisten := budget.AddEvictListener(func(key string) {
		sessionID, ok := strings.CutPrefix(key, prefix)
		if !ok {
			return
		}
		owner := weakWriter.Value()
		if owner == nil {
			return
		}
		owner.mu.Lock()
		delete(owner.replays, sessionID)
		owner.mu.Unlock()
	})
	w.mu.Lock()
	w.unlisten = unlisten
	w.mu.Unlock()
}

// Release drops the budget listener, releases every charge this writer holds
// and drops the cached replays. The writer stays usable but unbounded until a
// budget is set again.
func (w *JSONLSessionWriter) Release() {
	if w == nil {
		return
	}
	w.mu.Lock()
	budget := w.budget
	unlisten := w.unlisten
	w.budget = nil
	w.unlisten = nil
	w.replays = make(map[string]*replayState)
	w.mu.Unlock()
	if unlisten != nil {
		unlisten()
	}
	if budget != nil {
		budget.dropPrefix(fmt.Sprintf("%s%d:", replayBudgetKeyPrefix, w.id))
	}
}

// dropPrefix drops every charge whose key starts with prefix and tells their
// owners through the evict listeners. It is how a writer's Release and a
// budget rebind give back the bytes the writer held.
func (b *MemoryBudget) dropPrefix(prefix string) {
	if b == nil || prefix == "" {
		return
	}
	b.mu.Lock()
	var dropped []string
	for key := range b.charges {
		if strings.HasPrefix(key, prefix) {
			dropped = append(dropped, key)
		}
	}
	for _, key := range dropped {
		b.used -= b.charges[key]
		delete(b.charges, key)
		b.removeOrderLocked(key)
	}
	listeners := b.listenersLocked()
	b.mu.Unlock()
	notifyEvicted(listeners, dropped)
}

const replayBudgetKeyPrefix = "replay:"

// nextWriterID hands each writer its own budget key namespace. Two writers in
// one process (the runtime's and the fact source's) can hold a replay of the
// same session at once; sharing a key would count the two copies as one charge
// and let one writer's eviction drop the other's entry.
var nextWriterID atomic.Int64

// budgetKey names this writer's charge for a session.
func (w *JSONLSessionWriter) budgetKey(sessionID string) string {
	return fmt.Sprintf("%s%d:%s", replayBudgetKeyPrefix, w.id, sessionID)
}

// chargeReplay records the decoded size of the cached replay for sessionID.
// The estimate walks the whole timeline, so it only runs when the cached
// events grew; a read that appended nothing just refreshes the recency.
// It must be called without w.mu held: the budget notifies its evict listeners
// synchronously, and this writer's listener takes w.mu.
func (w *JSONLSessionWriter) chargeReplay(sessionID string, state *replayState) {
	w.mu.Lock()
	budget := w.budget
	w.mu.Unlock()
	if budget == nil {
		return
	}
	key := w.budgetKey(sessionID)
	if state.charged == len(state.events) {
		budget.Touch(key)
		return
	}
	state.charged = len(state.events)
	if !budget.Register(key, EstimateEventsBytes(state.events)) {
		budget.Evict(key)
		// A budget can drop the entry before this writer's listener is
		// registered (SetMemoryBudget binds them in sequence), so the cache
		// drops it here too instead of holding an uncharged replay.
		w.mu.Lock()
		if w.replays[sessionID] == state {
			delete(w.replays, sessionID)
		}
		w.mu.Unlock()
	}
}

func (w *JSONLSessionWriter) Append(ctx context.Context, sessionID string, layer EventLayer, event SessionEvent) (SessionEvent, error) {
	if err := contextErr(ctx); err != nil {
		return SessionEvent{}, err
	}
	// The session id becomes a directory name; reject anything that is not a
	// single path segment before it reaches filepath.Join.
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return SessionEvent{}, err
	}
	if strings.TrimSpace(event.Type) == "" {
		return SessionEvent{}, errors.New("event type is required")
	}

	unlock := w.sessionLock(sessionID)
	defer unlock()

	w.mu.Lock()
	next, known := w.nextSeq[sessionID]
	w.mu.Unlock()
	if !known {
		replay, err := w.replayForSessionLocked(sessionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return SessionEvent{}, err
		}
		if replay != nil {
			next = replay.LastSeq + 1
		} else {
			next = 1
		}
	}

	event.Seq = next
	w.mu.Lock()
	w.nextSeq[sessionID] = next + 1
	w.mu.Unlock()
	if strings.TrimSpace(event.EventID) == "" {
		event.EventID = fmt.Sprintf("%s-%d", sessionID, event.Seq)
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = now()
	}

	// A session marked v2 (one written from now on) externalises the huge
	// message bodies into blobs and records byte offsets for each event. An
	// older session stays inline and unindexed: it is only read, never rewritten.
	v2, err := w.sessionV2(sessionID)
	if err != nil {
		return SessionEvent{}, err
	}
	if v2 {
		if _, err := externalizeEventPayload(ctx, w.blobsStore(), sessionID, event.Payload); err != nil {
			return SessionEvent{}, err
		}
	}

	data, err := json.Marshal(event)
	if err != nil {
		return SessionEvent{}, fmt.Errorf("marshal session event: %w", err)
	}
	data = append(data, '\n')

	path := filepath.Join(".agents", "data", "sessions", sessionID, layerFile(layer))
	// Appending to a packed log would start a second file and leave the history
	// behind it: expand it first, then write as usual.
	if Packed(w.fileStore, path) {
		if err := UnpackLayer(w.fileStore, path); err != nil {
			return SessionEvent{}, err
		}
	}
	// An index, whichever location it lives in, has to keep up with new events
	// or the coverage check rejects it on the next read.
	indexPath := ""
	if v2 {
		indexPath = layerIndexPath(path)
	} else if derived := derivedLayerIndexPath(path); derived != "" && w.fileStore.Exists(derived) {
		indexPath = derived
	} else if w.fileStore.Exists(layerIndexPath(path)) {
		indexPath = layerIndexPath(path)
	}
	offset := int64(0)
	if indexPath != "" {
		if sizer, ok := w.fileStore.(FileReaderAt); ok {
			if size, sizeErr := sizer.Size(path); sizeErr == nil {
				offset = size
			}
		}
	}
	if err := w.fileStore.Append(path, data); err != nil {
		return SessionEvent{}, fmt.Errorf("append session event: %w", err)
	}
	if indexPath != "" {
		// The index is what makes a turn readable without loading the whole log.
		// A failure here must not lose the event: a reader without the index
		// falls back to the whole file, so this is best-effort.
		_ = appendLayerIndexRecordAt(w.fileStore, indexPath, LayerIndex{Seq: event.Seq, Offset: offset, Length: int64(len(data))})
	}
	w.mu.Lock()
	w.publishLocked(sessionID, event)
	w.mu.Unlock()
	return event, nil
}

func (w *JSONLSessionWriter) Subscribe(ctx context.Context, sessionID string, afterSeq int64) (<-chan SessionEvent, error) {
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	unlock := w.sessionLock(sessionID)
	defer unlock()
	replay, err := w.replayForSessionLocked(sessionID)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if replay == nil {
		return nil, ErrNotFound
	}
	// Only the events this subscriber will actually receive need buffer space:
	// sizing the channel by the whole transcript made every idle follower of a
	// long session hold a buffer proportional to its entire history.
	ahead := 0
	for _, event := range replay.Events {
		if event.Seq > afterSeq {
			ahead++
		}
	}
	ch := make(chan SessionEvent, ahead+64)
	for _, event := range replay.Events {
		if event.Seq > afterSeq {
			ch <- event
		}
	}
	// Register after filling: the session lock keeps appends out until the
	// subscriber is visible, so no event can land between replay and subscribe.
	w.mu.Lock()
	w.nextSubID++
	subID := w.nextSubID
	if w.subs[sessionID] == nil {
		w.subs[sessionID] = make(map[int]chan SessionEvent)
	}
	w.subs[sessionID][subID] = ch
	w.mu.Unlock()

	go func() {
		<-ctx.Done()
		w.mu.Lock()
		if subscribers := w.subs[sessionID]; subscribers != nil {
			if _, exists := subscribers[subID]; exists {
				delete(subscribers, subID)
				close(ch)
				if len(subscribers) == 0 {
					delete(w.subs, sessionID)
				}
			}
		}
		w.mu.Unlock()
	}()
	return ch, nil
}

func (w *JSONLSessionWriter) publishLocked(sessionID string, event SessionEvent) {
	for subID, ch := range w.subs[sessionID] {
		select {
		case ch <- event:
		default:
			// Disconnect slow subscribers. They can reconnect with
			// Last-Event-ID and receive the missed events from JSONL.
			delete(w.subs[sessionID], subID)
			close(ch)
		}
	}
	if len(w.subs[sessionID]) == 0 {
		delete(w.subs, sessionID)
	}
	w.fanOutLocked(SessionEventEnvelope{SessionID: sessionID, Event: event})
}

func (w *JSONLSessionWriter) fanOutLocked(envelope SessionEventEnvelope) {
	for subID, ch := range w.allSubs {
		select {
		case ch <- envelope:
		default:
			// A workspace reader that fell behind reconnects and asks for a
			// fresh snapshot, so dropping it is cheaper than buffering history.
			delete(w.allSubs, subID)
			close(ch)
		}
	}
}

// NotifySessionChanged tells workspace subscribers that a session's row moved
// outside the event log. The archive marker is written beside the transcript,
// not appended to it, so without this a reader would keep listing the row.
func (w *JSONLSessionWriter) NotifySessionChanged(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fanOutLocked(SessionEventEnvelope{SessionID: sessionID, Changed: true})
}

// SubscribeAll returns a channel receiving every appended event of every
// session. Events appended before the call are not replayed: a caller starts
// from a snapshot it read itself.
func (w *JSONLSessionWriter) SubscribeAll(ctx context.Context) (<-chan SessionEventEnvelope, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ch := make(chan SessionEventEnvelope, 256)
	w.mu.Lock()
	w.nextAllSubID++
	subID := w.nextAllSubID
	w.allSubs[subID] = ch
	w.mu.Unlock()

	go func() {
		<-ctx.Done()
		w.mu.Lock()
		if current, ok := w.allSubs[subID]; ok {
			delete(w.allSubs, subID)
			close(current)
		}
		w.mu.Unlock()
	}()
	return ch, nil
}

// ReadEventsRange reads the events of one layer whose seq lies in [fromSeq,
// toSeq]. With a per-layer offset index only the matching byte ranges are read
// (ReadRange); a session without one (an old session) reads the whole layer
// exactly as before.
func (w *JSONLSessionWriter) ReadEventsRange(
	ctx context.Context,
	sessionID string,
	layer EventLayer,
	fromSeq int64,
	toSeq int64,
) ([]SessionEvent, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return nil, err
	}
	path, err := SessionLayerPath(sessionID, layer)
	if err != nil {
		return nil, err
	}
	events, indexed, err := ReadLayerEvents(ctx, w.fileStore, path, fromSeq, toSeq)
	if err != nil {
		return nil, err
	}
	if indexed {
		return events, nil
	}
	// No index: the old path, the whole layer (including a packed archive).
	data, readErr := w.fileStore.Read(path)
	if readErr != nil {
		if !errors.Is(readErr, ErrNotFound) {
			return nil, readErr
		}
		packed, packedErr := Unpack(w.fileStore, path+PackedSuffix)
		if packedErr != nil {
			return nil, nil
		}
		data = packed
	} else {
		// An old session has no byte offset index yet. Build it from the bytes
		// this request already read, once: later reads of any turn then pay
		// only for their own range instead of the whole layer.
		w.backfillLayerIndex(sessionID, path, data)
	}
	replay := &SessionReplay{}
	if err := decodeEventLines(data, replay); err != nil {
		return nil, err
	}
	kept := make([]SessionEvent, 0, len(replay.Events))
	for _, event := range replay.Events {
		if event.Seq < fromSeq || event.Seq > toSeq {
			continue
		}
		kept = append(kept, event)
	}
	return kept, nil
}

// backfillLayerIndex writes the byte offset index for a layer of an old
// session. The index is derived from the log and never rewrites it, so a
// failure (or a log the coverage check cannot accept) just leaves the reader
// on the whole-file path. Re-reading under the session lock keeps the index
// and the file in step with any append that landed meanwhile.
func (w *JSONLSessionWriter) backfillLayerIndex(sessionID, path string, data []byte) {
	derived := derivedLayerIndexPath(path)
	if derived == "" {
		return
	}
	entries, ok := buildLayerIndex(data)
	if !ok {
		return
	}
	unlock := w.sessionLock(sessionID)
	defer unlock()
	if _, ok := usableLayerIndexEntries(w.fileStore, path); ok {
		return
	}
	// The bytes the caller read are reused when the layer has not grown since;
	// otherwise the log is read again under the lock so the index covers it to
	// the last byte.
	grown := true
	if sizer, ok := w.fileStore.(FileReaderAt); ok {
		if size, err := sizer.Size(path); err == nil {
			grown = size != int64(len(data))
		}
	}
	if grown {
		fresh, err := w.fileStore.Read(path)
		if err != nil {
			return
		}
		var built bool
		entries, built = buildLayerIndex(fresh)
		if !built {
			return
		}
	}
	_ = w.fileStore.Write(derived, encodeLayerIndex(entries))
}

func (w *JSONLSessionWriter) Replay(ctx context.Context, sessionID string) (*SessionReplay, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	// A bad id must not be readable either: Replay opens the same paths
	// Append writes, so the same segment rule applies.
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return nil, err
	}

	unlock := w.sessionLock(sessionID)
	defer unlock()
	return w.replayForSessionLocked(sessionID)
}

// replayForSessionLocked reads and decodes what is new for one session. The
// caller must hold that session's lock; the replay state is only touched under
// it, so two sessions never wait on each other.
func (w *JSONLSessionWriter) replayForSessionLocked(sessionID string) (*SessionReplay, error) {
	w.mu.Lock()
	state := w.replays[sessionID]
	if state == nil {
		state = &replayState{offsets: make(map[EventLayer]int64, 3)}
		w.replays[sessionID] = state
	}
	w.mu.Unlock()
	for _, layer := range []EventLayer{LayerFlow, LayerTeam, LayerAgent} {
		path := filepath.Join(".agents", "data", "sessions", sessionID, layerFile(layer))
		data, start, present, err := w.readLayer(path, state.offsets[layer])
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		consumed := completeLineBytes(data)
		if consumed == 0 {
			continue
		}
		snapshot := &SessionReplay{}
		if err := decodeEventLines(data[:consumed], snapshot); err != nil {
			return nil, err
		}
		// Layers advance independently, so the appended events interleave with
		// the ones already read: merge by Seq instead of appending to the tail.
		state.events = mergeEvents(state.events, snapshot.Events)
		if snapshot.LastSeq > state.lastSeq {
			state.lastSeq = snapshot.LastSeq
		}
		state.skipped += snapshot.Skipped
		state.offsets[layer] = start + int64(consumed)
	}

	if len(state.events) == 0 {
		return nil, ErrNotFound
	}
	w.chargeReplay(sessionID, state)
	if state.skipped > 0 {
		// Visible, not silent: the session still works, but whoever reads the
		// log should know a line is missing from it.
		logging.Warn("session event log has undecodable lines", map[string]any{
			"session_id": sessionID,
			"skipped":    state.skipped,
			"last_seq":   state.lastSeq,
		})
	}
	// The slice is shared with the cache and with every caller that keeps it,
	// so callers must treat Events as read-only. Appends go past the returned
	// length, which leaves what they are holding unchanged.
	return &SessionReplay{
		SessionID: sessionID,
		Events:    state.events,
		LastSeq:   state.lastSeq,
		Skipped:   state.skipped,
	}, nil
}

// mergeEvents merges two Seq-ordered event slices, keeping one copy of a Seq
// that appears in both. The common case — one layer appending past everything
// already read — takes the append path.
func mergeEvents(sorted, appended []SessionEvent) []SessionEvent {
	if len(appended) == 0 {
		return sorted
	}
	if len(sorted) == 0 {
		return appended
	}
	if sorted[len(sorted)-1].Seq < appended[0].Seq {
		return append(sorted, appended...)
	}
	merged := make([]SessionEvent, 0, len(sorted)+len(appended))
	left, right := 0, 0
	for left < len(sorted) && right < len(appended) {
		switch {
		case sorted[left].Seq < appended[right].Seq:
			merged = append(merged, sorted[left])
			left++
		case sorted[left].Seq > appended[right].Seq:
			merged = append(merged, appended[right])
			right++
		default:
			merged = append(merged, appended[right])
			left++
			right++
		}
	}
	merged = append(merged, sorted[left:]...)
	merged = append(merged, appended[right:]...)
	return merged
}

// replayState is the incremental replay position of one session.
type replayState struct {
	offsets map[EventLayer]int64
	events  []SessionEvent
	lastSeq int64
	skipped int
	// charged is the event count the current budget charge was computed from:
	// a read that appended nothing reuses the charge instead of walking the
	// whole timeline again.
	charged int
}

// readLayer returns the bytes appended to one layer file since offset. start is
// where those bytes begin (0 when the layer has to be read again from the top
// because it shrank), and present is false when the file does not exist yet.
func (w *JSONLSessionWriter) readLayer(path string, offset int64) (data []byte, start int64, present bool, err error) {
	data, start, present, err = w.readLayerIncremental(path, offset)
	if err != nil || present {
		return data, start, present, err
	}
	// An archived conversation keeps its log compressed: nothing will be appended
	// to it, so it is read whole and decompressed instead of fitted into the
	// incremental reader.
	whole, unpackErr := Unpack(w.fileStore, path+PackedSuffix)
	if unpackErr != nil {
		return nil, 0, false, nil
	}
	return whole, 0, true, nil
}

func (w *JSONLSessionWriter) readLayerIncremental(path string, offset int64) (data []byte, start int64, present bool, err error) {
	if reader, ok := w.fileStore.(FileReaderAt); ok {
		size, sizeErr := reader.Size(path)
		if errors.Is(sizeErr, ErrNotFound) {
			return nil, 0, false, nil
		}
		if sizeErr != nil {
			return nil, 0, false, sizeErr
		}
		if size < offset {
			offset = 0
		}
		if size == offset {
			return nil, offset, true, nil
		}
		appended, readErr := reader.ReadFrom(path, offset)
		if errors.Is(readErr, ErrNotFound) {
			return nil, 0, false, nil
		}
		if readErr != nil {
			return nil, 0, false, readErr
		}
		return appended, offset, true, nil
	}
	whole, readErr := w.fileStore.Read(path)
	if errors.Is(readErr, ErrNotFound) {
		return nil, 0, false, nil
	}
	if readErr != nil {
		return nil, 0, false, readErr
	}
	return whole, 0, true, nil
}

// completeLineBytes returns the length of the prefix that ends at the last
// newline. A torn final line stays unread until the next replay: decoding it now
// would either drop an event or read half of one, and moving the offset past it
// would lose it for good.
func completeLineBytes(data []byte) int {
	index := bytes.LastIndexByte(data, '\n')
	if index < 0 {
		return 0
	}
	return index + 1
}

// decodeEventLines fills replay from one layer file.
//
// A line that cannot be decoded is counted and skipped, not returned as an
// error: one damaged line used to make the whole session unreadable, and since
// the first Append initialises its sequence counter from a replay, it also made
// the session permanently unwritable — the conversation died from a single bad
// byte. sessionlist already skips bad lines when it lists sessions, so the two
// readers now agree.
//
// The torn final line is handled separately above (a file that does not end in
// "\n" has a partial write), because that is a normal crash artefact rather than
// damage.
func decodeEventLines(data []byte, replay *SessionReplay) error {
	content := string(data)
	lines := strings.Split(content, "\n")
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		// The last line may be a partial write left by a crashed process.
		lines = lines[:len(lines)-1]
	}

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		var envelope struct {
			types.EventHeader
			Payload json.RawMessage `json:"payload,omitempty"`
		}
		if err := json.Unmarshal([]byte(line), &envelope); err != nil {
			replay.Skipped++
			continue
		}
		event := SessionEvent{EventHeader: envelope.EventHeader}
		if len(envelope.Payload) > 0 {
			if err := json.Unmarshal(envelope.Payload, &event.Payload); err != nil {
				replay.Skipped++
				continue
			}
			var entries map[string]json.RawMessage
			if err := json.Unmarshal(envelope.Payload, &entries); err == nil {
				for _, key := range rawPayloadKeys {
					if raw, ok := entries[key]; ok && len(raw) > 0 {
						if event.payloadRaw == nil {
							event.payloadRaw = make(map[string][]byte, len(rawPayloadKeys))
						}
						// The RawMessage already is a copy of the entry's bytes.
						event.payloadRaw[key] = raw
					}
				}
			}
		}
		replay.Events = append(replay.Events, event)
		if event.Seq > replay.LastSeq {
			replay.LastSeq = event.Seq
		}
	}
	return nil
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func now() time.Time {
	return time.Now().UTC()
}
