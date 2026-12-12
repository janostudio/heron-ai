package view

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRecordCacheHitsOnlyAtTheSameSequence(t *testing.T) {
	cache := newRecordCache()
	facts := &eval.SessionFacts{FlowSessionID: "fs_test_session"}
	cache.put("fs_test_session", facts, 42)

	got, ok := cache.get("fs_test_session", 42)
	require.True(t, ok, "the same sequence means the derivation is still valid")
	assert.Same(t, facts, got)

	if _, ok := cache.get("fs_test_session", 43); ok {
		t.Fatal("a newer sequence must not be served from the cached derivation")
	}
}

func TestRecordCacheEvictsOldestSession(t *testing.T) {
	cache := newRecordCache()
	ids := []string{"fs_a", "fs_b", "fs_c", "fs_d", "fs_e", "fs_f", "fs_g", "fs_h", "fs_i"}
	for _, id := range ids {
		cache.put(id, &eval.SessionFacts{FlowSessionID: id}, 1)
	}

	if _, ok := cache.get("fs_a", 1); ok {
		t.Fatal("the oldest entry must go once the cache is full")
	}
	for _, id := range ids[1:] {
		if _, ok := cache.get(id, 1); !ok {
			t.Fatalf("%s must still be cached", id)
		}
	}
}

func TestRecordCacheNilIsSafe(t *testing.T) {
	var cache *recordCache
	if _, ok := cache.get("fs_x", 1); ok {
		t.Fatal("a nil cache cannot answer")
	}
	cache.put("fs_x", &eval.SessionFacts{}, 1) // must not panic
}

// A request that finds nothing new reuses the derivation; one that finds an
// appended event re-derives once. That pair is what keeps a repeated record
// request cheap without ever serving a stale timeline.
func TestSessionFactsReusesDerivationUntilAnEventArrives(t *testing.T) {
	root := t.TempDir()
	fileStore := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriter(fileStore)
	ctx := context.Background()
	sessionID := "fs_view_test"

	_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
	})
	require.NoError(t, err)

	handler := &Handler{sessions: writer, files: fileStore, records: newRecordCache()}

	first, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)
	second, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)
	assert.Same(t, first, second, "nothing was appended, so the derivation stands")

	_, err = writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_test_turn"},
	})
	require.NoError(t, err)

	third, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)
	assert.NotSame(t, first, third)
	assert.Len(t, third.Events, 2)
}
