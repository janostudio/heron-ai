package view

import (
	"context"
	"fmt"
	"strings"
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
	cache.put("fs_test_session", facts, 42, 0)

	got, ok := cache.get("fs_test_session", 42)
	require.True(t, ok, "the same sequence means the derivation is still valid")
	assert.Equal(t, facts.FlowSessionID, got.FlowSessionID)
	assert.Nil(t, got.Events, "the cached entry must not hold the event timeline")
	// The hit must hand back the cache's own entry, not a re-derivation.
	cache.mu.Lock()
	entry := cache.entries["fs_test_session"]
	cache.mu.Unlock()
	assert.Same(t, entry.facts, got, "a cache hit must return the stored derivation")

	if _, ok := cache.get("fs_test_session", 43); ok {
		t.Fatal("a newer sequence must not be served from the cached derivation")
	}
}

func TestRecordCacheEvictsLeastRecentlyUsedSession(t *testing.T) {
	cache := newRecordCache()
	ids := []string{"fs_a", "fs_b", "fs_c", "fs_d", "fs_e", "fs_f", "fs_g", "fs_h", "fs_i"}
	for _, id := range ids[:8] {
		cache.put(id, &eval.SessionFacts{FlowSessionID: id}, 1, 0)
	}

	// Touching fs_a makes it the most recently used, so the least recently
	// used entry is fs_b rather than the oldest insertion.
	if _, ok := cache.get("fs_a", 1); !ok {
		t.Fatal("fs_a must be cached before the eviction")
	}
	cache.put(ids[8], &eval.SessionFacts{FlowSessionID: ids[8]}, 1, 0)

	if _, ok := cache.get("fs_b", 1); ok {
		t.Fatal("the least recently used entry must go once the cache is full")
	}
	for _, id := range []string{"fs_a", "fs_c", "fs_d", "fs_e", "fs_f", "fs_g", "fs_h", "fs_i"} {
		if _, ok := cache.get(id, 1); !ok {
			t.Fatalf("%s must still be cached", id)
		}
	}
	assert.Len(t, cache.entries, cache.maxKeep, "maxKeep is an upper bound on cached sessions")
}

func TestRecordCacheEvictsByByteBudget(t *testing.T) {
	budget := storage.NewMemoryBudget(100)
	cache := newRecordCacheWithBudget(budget)
	cache.put("fs_a", &eval.SessionFacts{FlowSessionID: "fs_a"}, 1, 60)
	cache.put("fs_b", &eval.SessionFacts{FlowSessionID: "fs_b"}, 1, 60)

	if _, ok := cache.get("fs_a", 1); ok {
		t.Fatal("fs_a must be evicted when fs_b pushes the total over the budget")
	}
	if _, ok := cache.get("fs_b", 1); !ok {
		t.Fatal("fs_b must stay cached")
	}
	assert.Equal(t, int64(60), budget.Used())
}

func TestRecordCacheNilIsSafe(t *testing.T) {
	var cache *recordCache
	if _, ok := cache.get("fs_x", 1); ok {
		t.Fatal("a nil cache cannot answer")
	}
	cache.put("fs_x", &eval.SessionFacts{}, 1, 0) // must not panic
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
	assert.Equal(t, first.FlowSessionID, second.FlowSessionID)
	assert.Same(t, first.Graph, second.Graph, "nothing was appended, so the derivation is reused")
	assert.Len(t, second.Events, 1, "the cached derivation is served with the timeline refilled")

	_, err = writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_test_turn"},
	})
	require.NoError(t, err)

	third, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)
	assert.NotSame(t, first.Graph, third.Graph, "an appended event re-derives the facts")
	assert.Len(t, third.Events, 2)
}

// The cache entry must not keep a reference to the timeline it was derived
// from: eval.SessionFacts.Events would otherwise pin an evicted slice.
func TestRecordCacheDoesNotHoldEvents(t *testing.T) {
	cache := newRecordCache()
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs_test_session"}},
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events}
	cache.put("fs_test_session", facts, 1, storage.EstimateEventsBytes(events))

	stored, ok := cache.get("fs_test_session", 1)
	require.True(t, ok)
	cache.mu.Lock()
	entry := cache.entries["fs_test_session"]
	cache.mu.Unlock()
	assert.Nil(t, entry.facts.Events)
	assert.Nil(t, stored.Events)

	refilled := withEvents(stored, events)
	assert.Len(t, refilled.Events, 1)
}

// close drops the entries, releases their charges and removes the budget
// listener, so a finished handler leaves nothing behind in the shared budget.
func TestRecordCacheCloseReleasesCharges(t *testing.T) {
	budget := storage.NewMemoryBudget(1 << 20)
	cache := newRecordCacheWithBudget(budget)
	cache.put("fs_a", &eval.SessionFacts{FlowSessionID: "fs_a"}, 1, 50)
	require.Equal(t, int64(50), budget.Used())

	cache.close()

	assert.Equal(t, int64(0), budget.Used(), "close must give the charges back")
	cache.mu.Lock()
	left := len(cache.entries)
	cache.mu.Unlock()
	assert.Zero(t, left, "close must drop the cached derivations")
	if _, ok := cache.get("fs_a", 1); ok {
		t.Fatal("a closed cache cannot answer")
	}
	// A second close is a no-op rather than a double release.
	cache.close()
	assert.Equal(t, int64(0), budget.Used())
}

// The handler owns the record cache and the fact source; Close gives back the
// budget they charged so the process-wide budget does not keep them.
func TestHandlerCloseReleasesOwnedCaches(t *testing.T) {
	budget := storage.NewMemoryBudget(1 << 20)
	handler := &Handler{records: newRecordCacheWithBudget(budget)}
	handler.records.put("fs_a", &eval.SessionFacts{FlowSessionID: "fs_a"}, 1, 50)
	require.Equal(t, int64(50), budget.Used())

	handler.Close()

	assert.Equal(t, int64(0), budget.Used())
	var nilHandler *Handler
	nilHandler.Close() // must not panic
}

// The record cache must charge the derived facts it actually keeps, not the
// event timeline the storage replay cache already owns: charging the timeline
// here counts one session twice and evicts it under its own weight. The large
// payload below sits on an event the derivation does not retain, so the facts
// are small while the timeline is large.
func TestRecordCacheChargesFactsNotTimeline(t *testing.T) {
	root := t.TempDir()
	fileStore := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriter(fileStore)
	ctx := context.Background()
	sessionID := "fs_record_charge"

	big := strings.Repeat("x", 1<<20)
	for i := 0; i < 4; i++ {
		_, err := writer.Append(ctx, sessionID, storage.LayerAgent, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventAgentTurnStarted, FlowSessionID: sessionID,
				FlowTurnID: "ft_charge", CallTurnID: fmt.Sprintf("tt_charge:call_%d", i),
			},
			Payload: map[string]any{"input": big},
		})
		require.NoError(t, err)
	}

	handler := &Handler{sessions: writer, files: fileStore, records: newRecordCache()}
	facts, err := handler.sessionFacts(ctx, sessionID)
	require.NoError(t, err)

	timeline := storage.EstimateEventsBytes(facts.Events)
	charge := eval.EstimateFactsBytes(facts)
	t.Logf("record cache charge=%d bytes, timeline=%d bytes", charge, timeline)
	require.Greater(t, timeline, int64(4<<20), "the fixture's timeline must be large")
	require.Greater(t, charge, int64(0))
	require.Less(t, charge, timeline/4, "the record cache must charge the derived facts, not the timeline")
}
