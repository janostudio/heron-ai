package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// seedOldSession writes an old-format session (no v2 marker, no index) whose
// flow layer holds the given lines.
func seedOldSession(t *testing.T, lines ...string) (*FileStoreImpl, string, string) {
	t.Helper()
	store := NewFileStore(t.TempDir())
	const sessionID = "fs_old_lazy"
	path, err := SessionLayerPath(sessionID, LayerFlow)
	require.NoError(t, err)
	require.NoError(t, store.Write(path, []byte(strings.Join(lines, "\n")+"\n")))
	return store, sessionID, path
}

func oldFlowLine(seq int) string {
	return fmt.Sprintf(`{"seq":%d,"event_id":"e%d","type":"session.turn.started","created_at":"2026-01-02T03:04:05Z","flow_turn_id":"ft_1","payload":{"input":"q%d"}}`, seq, seq, seq)
}

// Reading an old session's range builds a derived index outside the session
// directory: the session keeps only what it owned, and the next read of any
// range no longer loads the whole layer.
func TestOldSessionBackfillsDerivedIndexOnRangeRead(t *testing.T) {
	ctx := context.Background()
	store, sessionID, path := seedOldSession(t, oldFlowLine(1), oldFlowLine(2), oldFlowLine(3))
	writer := NewJSONLSessionWriter(store)

	events, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 1, 2)
	require.NoError(t, err)
	require.Equal(t, []int64{1, 2}, seqsOf(events))

	sessionDir := strings.TrimSuffix(path, "/flow.jsonl")
	names, err := store.List(sessionDir)
	require.NoError(t, err)
	require.Equal(t, []string{"flow.jsonl"}, names, "the old session directory gains no file")

	derived := derivedLayerIndexPath(path)
	require.True(t, store.Exists(derived), "the derived index is written to the cache tree")
	if _, ok := usableLayerIndexEntries(store, path); !ok {
		t.Fatal("the derived index must be usable")
	}

	// A second read comes through the index: the layer is read by range only.
	recording := newRecordingStore(store)
	events, err = NewJSONLSessionWriter(recording).ReadEventsRange(ctx, sessionID, LayerFlow, 2, 3)
	require.NoError(t, err)
	require.Equal(t, []int64{2, 3}, seqsOf(events))
	require.Equal(t, 0, recording.readFor[path], "the layer file must not be read whole again")
}

// After the backfill, events appended to the old session keep the derived
// index covering the log.
func TestOldSessionAppendKeepsDerivedIndex(t *testing.T) {
	ctx := context.Background()
	store, sessionID, path := seedOldSession(t, oldFlowLine(1), oldFlowLine(2))
	writer := NewJSONLSessionWriter(store)

	_, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 1, 2)
	require.NoError(t, err)
	require.True(t, store.Exists(derivedLayerIndexPath(path)))

	_, err = writer.Append(ctx, sessionID, LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": "q3"},
	})
	require.NoError(t, err)

	indexed, ok := usableLayerIndexEntries(store, path)
	require.True(t, ok, "the appended event left a gap the coverage check rejects")
	require.Len(t, indexed, 3)

	events, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 3, 3)
	require.NoError(t, err)
	require.Equal(t, []int64{3}, seqsOf(events))
}

// A log with a damaged line cannot be covered by an offset index; the read
// still answers (skipping the line) and no derived file is created.
func TestOldSessionDamagedLineSkipsBackfill(t *testing.T) {
	ctx := context.Background()
	store, sessionID, path := seedOldSession(t, oldFlowLine(1), "{not json", oldFlowLine(2))
	writer := NewJSONLSessionWriter(store)

	events, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 1, 2)
	require.NoError(t, err)
	require.Equal(t, []int64{1, 2}, seqsOf(events))
	require.False(t, store.Exists(derivedLayerIndexPath(path)), "a damaged log is not indexed")
}
