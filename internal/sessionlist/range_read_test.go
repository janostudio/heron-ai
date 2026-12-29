package sessionlist

import (
	"context"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// rangeRecordingStore wraps a FileStore and records which methods were called
// on which path, so a test can tell the indexed range read apart from a
// whole-file read.
type rangeRecordingStore struct {
	*storage.FileStoreImpl
	mu     sync.Mutex
	reads  map[string]int
	ranges map[string]int
}

func newRangeRecordingStore(inner *storage.FileStoreImpl) *rangeRecordingStore {
	return &rangeRecordingStore{FileStoreImpl: inner, reads: map[string]int{}, ranges: map[string]int{}}
}

func (r *rangeRecordingStore) bump(bucket map[string]int, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket[path]++
}

func (r *rangeRecordingStore) Read(path string) ([]byte, error) {
	r.bump(r.reads, path)
	return r.FileStoreImpl.Read(path)
}

func (r *rangeRecordingStore) ReadRange(path string, offset, length int64) ([]byte, error) {
	r.bump(r.ranges, path)
	return r.FileStoreImpl.ReadRange(path, offset, length)
}

func (r *rangeRecordingStore) OpenRead(path string) (io.ReadCloser, error) {
	return r.FileStoreImpl.OpenRead(path)
}

func (r *rangeRecordingStore) count(bucket map[string]int, path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bucket[path]
}

// The event index reads a v2 layer through its byte offset index: the whole
// flow.jsonl is not loaded to tokenize it.
func TestReadLayerForIndexUsesRangeRead(t *testing.T) {
	inner := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(inner)
	const id = "fs_range_index"
	_, err := writer.Append(context.Background(), id, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: id},
		Payload:     map[string]any{"session": types.FlowSession{ID: id, FlowID: "demo", Status: types.SessionIdle}},
	})
	require.NoError(t, err)
	_, err = writer.Append(context.Background(), id, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: id, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": "hello"},
	})
	require.NoError(t, err)

	recording := newRangeRecordingStore(inner)
	_, err = ReindexSessions(recording, SessionsDir)
	require.NoError(t, err)

	flowPath := filepath.Join(SessionsDir, id, "flow.jsonl")
	require.Equal(t, 0, recording.count(recording.reads, flowPath),
		"the search index must read the layer by range, not whole")
	require.Positive(t, recording.count(recording.ranges, flowPath),
		"the layer events come from ReadRange")
}
