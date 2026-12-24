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
	"time"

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
type SessionEvent struct {
	types.EventHeader
	Payload map[string]any `json:"payload,omitempty"`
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
	replays      map[string]*replayState
	subs         map[string]map[int]chan SessionEvent
	nextSubID    int
	allSubs      map[int]chan SessionEventEnvelope
	nextAllSubID int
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

func NewJSONLSessionWriter(fileStore FileStore) *JSONLSessionWriter {
	return &JSONLSessionWriter{
		fileStore: fileStore,
		nextSeq:   make(map[string]int64),
		subs:      make(map[string]map[int]chan SessionEvent),
		replays:   make(map[string]*replayState),
		allSubs:   make(map[int]chan SessionEventEnvelope),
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
	if err := w.fileStore.Append(path, data); err != nil {
		return SessionEvent{}, fmt.Errorf("append session event: %w", err)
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

		var event SessionEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			replay.Skipped++
			continue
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
