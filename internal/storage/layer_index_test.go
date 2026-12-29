package storage

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// seedIndexedSession writes a v2 session whose flow layer carries the byte
// offset index beside it, and returns the writer, session id, layer path and
// the store.
func seedIndexedSession(t *testing.T, count int) (*JSONLSessionWriter, *FileStoreImpl, string, string) {
	t.Helper()
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_idx"
	for i := 1; i <= count; i++ {
		_, err := writer.Append(context.Background(), sessionID, LayerFlow, SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_1"},
			Payload:     map[string]any{"input": "event-payload"},
		})
		require.NoError(t, err)
	}
	path, err := SessionLayerPath(sessionID, LayerFlow)
	require.NoError(t, err)
	return writer, store, sessionID, path
}

func seqsOf(events []SessionEvent) []int64 {
	out := make([]int64, 0, len(events))
	for _, event := range events {
		out = append(out, event.Seq)
	}
	return out
}

// A complete index serves every event: the ranges read back match the replay.
func TestLayerIndexValidServesEveryEvent(t *testing.T) {
	ctx := context.Background()
	writer, store, sessionID, path := seedIndexedSession(t, 6)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 6)

	events, indexed, err := ReadLayerEvents(ctx, store, path, 1, 6)
	require.NoError(t, err)
	require.True(t, indexed, "a complete index is usable")
	require.Equal(t, seqsOf(replay.Events), seqsOf(events))

	lines, indexed, err := ReadLayerEventBytes(ctx, store, path, 1, 6)
	require.NoError(t, err)
	require.True(t, indexed)
	require.Len(t, lines, 6)

	// The range path is what the writer's range reader uses.
	ranged, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 2, 4)
	require.NoError(t, err)
	require.Equal(t, []int64{2, 3, 4}, seqsOf(ranged))
}

// A truncated index (a crash between the log append and the index append) must
// not be trusted: the reader falls back to the whole file and returns every
// event, never silently fewer.
func TestLayerIndexTruncatedFallsBackToWholeFile(t *testing.T) {
	ctx := context.Background()
	writer, store, sessionID, path := seedIndexedSession(t, 5)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)

	// Drop the tail of the index: two records short.
	indexPath := layerIndexPath(path)
	data, err := store.Read(indexPath)
	require.NoError(t, err)
	require.Greater(t, len(data), 2*layerIndexRecordBytes)
	require.NoError(t, store.Write(indexPath, data[:len(data)-2*layerIndexRecordBytes]))

	entries, err := ReadLayerIndex(store, path)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	_, ok := layerIndexUsable(store, path, entries)
	require.False(t, ok, "a short index does not cover the log")

	_, indexed, err := ReadLayerEvents(ctx, store, path, 1, 5)
	require.NoError(t, err)
	require.False(t, indexed, "a truncated index must not be trusted")

	lines, indexed, err := ReadLayerEventBytes(ctx, store, path, 1, 5)
	require.NoError(t, err)
	require.False(t, indexed)
	require.Nil(t, lines)

	// The range entry point falls back to the whole file: all events survive.
	got, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 1, 5)
	require.NoError(t, err)
	require.Equal(t, seqsOf(replay.Events), seqsOf(got), "no event is silently dropped")
}

// An index whose offsets point past the log (or with a negative length) is
// rejected without panicking; the reader falls back to the whole file.
func TestLayerIndexOutOfRangeFallsBack(t *testing.T) {
	ctx := context.Background()
	writer, store, sessionID, path := seedIndexedSession(t, 4)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)

	indexPath := layerIndexPath(path)
	data, err := store.Read(indexPath)
	require.NoError(t, err)
	// Corrupt the second entry: offset far past the file.
	copied := append([]byte(nil), data...)
	entries := decodeLayerIndex(copied)
	require.Len(t, entries, 4)
	entries[1].Offset = 1 << 20
	entries[1].Length = 1 << 10
	rebuilt := make([]byte, 0, len(entries)*layerIndexRecordBytes)
	for _, entry := range entries {
		rebuilt = append(rebuilt, encodeLayerIndexRecord(entry)...)
	}
	require.NoError(t, store.Write(indexPath, rebuilt))

	parsed, err := ReadLayerIndex(store, path)
	require.NoError(t, err)
	_, ok := layerIndexUsable(store, path, parsed)
	require.False(t, ok, "an out-of-range index is not usable")

	require.NotPanics(t, func() {
		_, indexed, err := ReadLayerEvents(ctx, store, path, 1, 4)
		require.NoError(t, err)
		require.False(t, indexed)
		_, indexed, err = ReadLayerEventBytes(ctx, store, path, 1, 4)
		require.NoError(t, err)
		require.False(t, indexed)
	})

	got, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 1, 4)
	require.NoError(t, err)
	require.Equal(t, seqsOf(replay.Events), seqsOf(got))

	// The range fallback itself refuses an out-of-range entry rather than
	// slicing past the buffer.
	_, err = readOneRangeFallback(store, path, LayerIndex{Seq: 2, Offset: 1 << 20, Length: 10})
	require.ErrorIs(t, err, ErrIndexOutOfRange)
	_, err = readOneRangeFallback(store, path, LayerIndex{Seq: 2, Offset: 0, Length: 0})
	require.ErrorIs(t, err, ErrIndexOutOfRange)
}

// recordingStore records which store methods were called on one layer path.
type recordingStore struct {
	*FileStoreImpl
	mu      sync.Mutex
	calls   map[string]int
	readFor map[string]int
}

func newRecordingStore(inner *FileStoreImpl) *recordingStore {
	return &recordingStore{FileStoreImpl: inner, calls: map[string]int{}, readFor: map[string]int{}}
}

func (r *recordingStore) record(method, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[method]++
	if method == "Read" {
		r.readFor[path]++
	}
}

func (r *recordingStore) Read(path string) ([]byte, error) {
	r.record("Read", path)
	return r.FileStoreImpl.Read(path)
}

func (r *recordingStore) Size(path string) (int64, error) {
	r.record("Size", path)
	return r.FileStoreImpl.Size(path)
}

func (r *recordingStore) ReadRange(path string, offset, length int64) ([]byte, error) {
	r.record("ReadRange", path)
	return r.FileStoreImpl.ReadRange(path, offset, length)
}

func (r *recordingStore) OpenRead(path string) (io.ReadCloser, error) {
	r.record("OpenRead", path)
	return r.FileStoreImpl.OpenRead(path)
}

// A session with an index is read through Size + ReadRange only: the whole
// layer file is never loaded.
func TestIndexedRangeReadNeverReadsWholeLayer(t *testing.T) {
	ctx := context.Background()
	_, store, sessionID, path := seedIndexedSession(t, 5)
	recording := newRecordingStore(store)

	// The reader is built on the recording store: every store call the range
	// read makes goes through it.
	events, err := NewJSONLSessionWriter(recording).ReadEventsRange(ctx, sessionID, LayerFlow, 2, 3)
	require.NoError(t, err)
	require.Len(t, events, 2)

	require.Equal(t, 0, recording.readFor[path], "the whole layer file must not be read")
	require.Positive(t, recording.calls["Size"], "the index check reads the layer size")
	require.Positive(t, recording.calls["ReadRange"], "the events are read by range")
}

// blob 32MB read cap: the boundary is enforced as a single-request limit.
func TestBlobReadCapAt32MB(t *testing.T) {
	ctx := context.Background()
	store := NewFileStore(t.TempDir())
	blobs := NewBlobStore(store)
	// Exactly at the cap: readable (the API's JSON body is padded to a valid
	// JSON document, so use a JSON string payload of that size).
	// The JSON document (quotes included) is exactly MaxBlobReadBytes.
	atCapDoc := bytes.Repeat([]byte("a"), MaxBlobReadBytes-2)
	atCapDoc = append(append([]byte{'"'}, atCapDoc...), '"')
	require.Equal(t, MaxBlobReadBytes, len(atCapDoc))
	atCap, err := blobs.Put(ctx, "fs_cap_ok", atCapDoc)
	require.NoError(t, err)
	var decoded string
	require.NoError(t, blobs.DecodeBlob(ctx, "fs_cap_ok", atCap.SHA, &decoded))
	require.Len(t, decoded, MaxBlobReadBytes-2)

	// One byte past the cap: the read stops with ErrBlobTooLarge.
	overDoc := append(append([]byte{'"'}, bytes.Repeat([]byte("a"), MaxBlobReadBytes-1)...), '"')
	require.Equal(t, MaxBlobReadBytes+1, len(overDoc))
	tooBig, err := blobs.Put(ctx, "fs_cap_over", overDoc)
	require.NoError(t, err)
	var ignored string
	require.ErrorIs(t, blobs.DecodeBlob(ctx, "fs_cap_over", tooBig.SHA, &ignored), ErrBlobTooLarge)
	_, err = blobs.ReadBlob(ctx, "fs_cap_over", tooBig.SHA)
	require.ErrorIs(t, err, ErrBlobTooLarge)
	_ = filepath.Separator
	_ = os.Getenv
}

// Consecutive events are one byte run: reading a turn's range opens the layer
// once, not once per event.
func TestReadLayerEventsCoalescesIntoOneRangeRead(t *testing.T) {
	ctx := context.Background()
	_, store, _, path := seedIndexedSession(t, 5)
	recording := newRecordingStore(store)

	events, indexed, err := ReadLayerEvents(ctx, recording, path, 2, 4)
	require.NoError(t, err)
	require.True(t, indexed)
	require.Len(t, events, 3)
	require.Equal(t, 1, recording.calls["ReadRange"], "a contiguous span is one range read")
	require.Equal(t, 0, recording.readFor[path], "the whole layer must not be read")

	lines, indexed, err := ReadLayerEventBytes(ctx, recording, path, 2, 4)
	require.NoError(t, err)
	require.True(t, indexed)
	require.Len(t, lines, 3)
	require.Equal(t, 2, recording.calls["ReadRange"], "one more range read for the whole span")
	require.Equal(t, 0, recording.readFor[path])
}
