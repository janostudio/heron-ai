package storage

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestMemoryBudgetEvictsLeastRecentlyUsed(t *testing.T) {
	budget := NewMemoryBudget(120)
	if !budget.Register("a", 60) {
		t.Fatal("register a")
	}
	if !budget.Register("b", 40) {
		t.Fatal("register b")
	}
	budget.Touch("a")
	if !budget.Register("c", 50) {
		t.Fatal("register c")
	}
	if _, ok := budget.charges["b"]; ok {
		t.Fatal("b must be evicted: it was the least recently used")
	}
	if _, ok := budget.charges["a"]; !ok {
		t.Fatal("a was touched and must stay")
	}
	if budget.Used() != 110 {
		t.Fatalf("used = %d, want 110", budget.Used())
	}
}

func TestMemoryBudgetConservesAccounting(t *testing.T) {
	budget := NewMemoryBudget(1000)
	budget.Register("a", 300)
	budget.Register("b", 200)
	if got := budget.Used(); got != 500 {
		t.Fatalf("used = %d, want 500", got)
	}
	// Re-registering the same key replaces its charge.
	budget.Register("a", 400)
	if got := budget.Used(); got != 600 {
		t.Fatalf("used after re-register = %d, want 600", got)
	}
	if !budget.Adjust("b", 100) {
		t.Fatal("adjust b")
	}
	if got := budget.Used(); got != 500 {
		t.Fatalf("used after adjust = %d, want 500", got)
	}
	freed := budget.Evict("a")
	if freed != 400 {
		t.Fatalf("evicted bytes = %d, want 400", freed)
	}
	if got := budget.Used(); got != 100 {
		t.Fatalf("used after evict = %d, want 100", got)
	}
	if budget.Evict("missing") != 0 {
		t.Fatal("evicting an unknown key releases nothing")
	}
}

func TestMemoryBudgetRefusesOversizedEntryWithoutEvictingOthers(t *testing.T) {
	budget := NewMemoryBudget(100)
	evicted := make(map[string]int)
	budget.AddEvictListener(func(key string) { evicted[key]++ })

	if !budget.Register("small", 40) {
		t.Fatal("small must fit")
	}
	if budget.Register("big", 200) {
		t.Fatal("an entry larger than the whole budget must not be kept")
	}
	if got := budget.Used(); got != 40 {
		t.Fatalf("used = %d, want 40: the refused entry must leave the others charged", got)
	}
	if _, ok := budget.charges["small"]; !ok {
		t.Fatal("small must stay charged")
	}
	if evicted["big"] == 0 {
		t.Fatal("the owner of a refused entry must be told it cannot be kept")
	}
	if evicted["small"] != 0 {
		t.Fatalf("the other entries must not be evicted, got %v", evicted)
	}

	// Growing an existing charge past the limit drops that charge alone.
	budget.Register("medium", 50)
	if budget.Adjust("medium", 200) {
		t.Fatal("a charge larger than the whole budget must not be kept")
	}
	if _, ok := budget.charges["medium"]; ok {
		t.Fatal("the oversized charge must be dropped")
	}
	if _, ok := budget.charges["small"]; !ok {
		t.Fatal("the other charges must survive an oversized Adjust")
	}
	if got := budget.Used(); got != 40 {
		t.Fatalf("used after oversized Adjust = %d, want 40", got)
	}
}

// Over the limit the least recently used entries are evicted for real, not
// only refused: the total after Register is never over the cap.
func TestMemoryBudgetEvictsDownToLimitAndNotifies(t *testing.T) {
	budget := NewMemoryBudget(100)
	var evicted []string
	budget.AddEvictListener(func(key string) { evicted = append(evicted, key) })
	budget.Register("a", 40)
	budget.Register("b", 40)
	budget.Touch("a")
	if !budget.Register("c", 60) {
		t.Fatal("c fits once b is evicted")
	}
	if budget.Used() != 100 {
		t.Fatalf("used = %d, want 100", budget.Used())
	}
	if len(evicted) != 1 || evicted[0] != "b" {
		t.Fatalf("evicted = %v, want [b]", evicted)
	}
	if _, ok := budget.charges["a"]; !ok {
		t.Fatal("a was touched and must stay")
	}
}

func TestMemoryBudgetNotifiesEvictedKeys(t *testing.T) {
	budget := NewMemoryBudget(100)
	var mu sync.Mutex
	evicted := make([]string, 0, 2)
	budget.AddEvictListener(func(key string) {
		mu.Lock()
		evicted = append(evicted, key)
		mu.Unlock()
	})
	budget.Register("a", 80)
	budget.Register("b", 80)
	mu.Lock()
	defer mu.Unlock()
	if len(evicted) != 1 || evicted[0] != "a" {
		t.Fatalf("evicted = %v, want [a]", evicted)
	}
}

func TestMemoryBudgetIsConcurrencySafe(t *testing.T) {
	budget := NewMemoryBudget(10_000)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for index := 0; index < 200; index++ {
				key := fmt.Sprintf("k-%d-%d", id, index%10)
				budget.Register(key, 64)
				budget.Touch(key)
				budget.Adjust(key, 32)
				budget.Evict(fmt.Sprintf("k-%d-%d", (id+1)%8, index%10))
			}
		}(worker)
	}
	wg.Wait()
	if budget.Used() < 0 {
		t.Fatalf("used must never go negative, got %d", budget.Used())
	}
}

func TestWriterChargesExplicitBudgetAndReleaseClearsIt(t *testing.T) {
	shared := NewMemoryBudget(1 << 20)
	writer := NewJSONLSessionWriterWithBudget(NewFileStore(t.TempDir()), shared)
	if _, err := writer.Append(context.Background(), "fs-budget", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-budget"},
		Payload:     map[string]any{"text": "0123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Replay(context.Background(), "fs-budget"); err != nil {
		t.Fatal(err)
	}
	if shared.Used() <= 0 {
		t.Fatalf("the replay must be charged to the budget: used=%d", shared.Used())
	}
	// Evicting through the shared budget drops the writer's cached replay.
	shared.Evict(writer.budgetKey("fs-budget"))
	if shared.Used() != 0 {
		t.Fatalf("eviction must release the charge: used=%d", shared.Used())
	}
	writer.mu.Lock()
	_, stillCached := writer.replays["fs-budget"]
	writer.mu.Unlock()
	if stillCached {
		t.Fatal("eviction from the budget must drop the writer's cached replay")
	}

	// Replay again, then Release: the charge and the listener both go.
	if _, err := writer.Replay(context.Background(), "fs-budget"); err != nil {
		t.Fatal(err)
	}
	if shared.Used() <= 0 {
		t.Fatalf("used after re-replay = %d, want > 0", shared.Used())
	}
	writer.Release()
	if shared.Used() != 0 {
		t.Fatalf("Release must release every charge: used=%d", shared.Used())
	}
	shared.mu.Lock()
	listeners := len(shared.listener)
	shared.mu.Unlock()
	if listeners != 0 {
		t.Fatalf("Release must unregister the eviction listener: listeners=%d", listeners)
	}
	writer.mu.Lock()
	cached := len(writer.replays)
	writer.mu.Unlock()
	if cached != 0 {
		t.Fatalf("Release must drop the cached replays: %d left", cached)
	}
}

// Reading the same session again must not walk the timeline to re-estimate
// it: only a read that appended events charges a new size.
func TestReplayReusesChargeWhenNoEventsWereAdded(t *testing.T) {
	ctx := context.Background()
	budget := NewMemoryBudget(1 << 20)
	writer := NewJSONLSessionWriterWithBudget(NewFileStore(t.TempDir()), budget)
	if _, err := writer.Append(ctx, "fs-steady", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-steady"},
		Payload:     map[string]any{"text": "0123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Replay(ctx, "fs-steady"); err != nil {
		t.Fatal(err)
	}
	usedAfterFirst := budget.Used()
	if usedAfterFirst <= 0 {
		t.Fatalf("the replay must be charged: used=%d", usedAfterFirst)
	}

	// A second read finds nothing new and keeps the same charge.
	writer.mu.Lock()
	state := writer.replays["fs-steady"]
	charged := state.charged
	writer.mu.Unlock()
	if charged != 1 {
		t.Fatalf("charged = %d, want 1", charged)
	}
	if _, err := writer.Replay(ctx, "fs-steady"); err != nil {
		t.Fatal(err)
	}
	if budget.Used() != usedAfterFirst {
		t.Fatalf("used after a read with no new events = %d, want %d", budget.Used(), usedAfterFirst)
	}

	// Appending an event makes the next read charge the larger timeline.
	if _, err := writer.Append(ctx, "fs-steady", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionUpdated, FlowSessionID: "fs-steady"},
		Payload:     map[string]any{"text": strings.Repeat("x", 4096)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Replay(ctx, "fs-steady"); err != nil {
		t.Fatal(err)
	}
	if budget.Used() <= usedAfterFirst {
		t.Fatalf("used after an append = %d, want > %d", budget.Used(), usedAfterFirst)
	}
	writer.mu.Lock()
	charged = writer.replays["fs-steady"].charged
	writer.mu.Unlock()
	if charged != 2 {
		t.Fatalf("charged after the append = %d, want 2", charged)
	}
}

// A session whose replay cannot fit the budget is still readable, but it is
// not kept cached, and it does not evict the sessions that do fit.
func TestOversizedReplayIsNotCachedAndKeepsTheOthers(t *testing.T) {
	ctx := context.Background()
	budget := NewMemoryBudget(5000)
	writer := NewJSONLSessionWriterWithBudget(NewFileStore(t.TempDir()), budget)
	appendEvent := func(sessionID string, payload map[string]any) {
		t.Helper()
		if _, err := writer.Append(ctx, sessionID, LayerFlow, SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
			Payload:     payload,
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendEvent("fs-small", map[string]any{"text": "tiny"})
	if _, err := writer.Replay(ctx, "fs-small"); err != nil {
		t.Fatal(err)
	}
	usedSmall := budget.Used()
	if usedSmall <= 0 || usedSmall > budget.Limit() {
		t.Fatalf("the small replay must be charged within the budget: used=%d", usedSmall)
	}

	appendEvent("fs-huge", map[string]any{"pad": strings.Repeat("x", 8192)})
	if _, err := writer.Replay(ctx, "fs-huge"); err != nil {
		t.Fatalf("replay oversized session: %v", err)
	}
	if budget.Used() != usedSmall {
		t.Fatalf("used = %d, want %d: the oversized replay neither charges nor evicts the others", budget.Used(), usedSmall)
	}
	writer.mu.Lock()
	_, hugeCached := writer.replays["fs-huge"]
	_, smallCached := writer.replays["fs-small"]
	writer.mu.Unlock()
	if hugeCached {
		t.Fatal("an oversized replay must not stay cached")
	}
	if !smallCached {
		t.Fatal("the cached replay that fits must survive")
	}
}

// A writer created without a budget must not attach itself to the process-wide
// budget: a transient fact-source writer would otherwise be held by the
// budget's listener for the lifetime of the process.
func TestTransientWriterIsNotPinnedByDefaultBudget(t *testing.T) {
	shared := DefaultMemoryBudget()
	beforeUsed := shared.Used()
	shared.mu.Lock()
	beforeListeners := len(shared.listener)
	shared.mu.Unlock()

	writer := NewJSONLSessionWriter(NewFileStore(t.TempDir()))
	if _, err := writer.Append(context.Background(), "fs-transient", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-transient"},
		Payload:     map[string]any{"text": "0123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Replay(context.Background(), "fs-transient"); err != nil {
		t.Fatal(err)
	}
	if shared.Used() != beforeUsed {
		t.Fatalf("an unbounded writer must not charge the default budget: before=%d after=%d", beforeUsed, shared.Used())
	}
	shared.mu.Lock()
	listeners := len(shared.listener)
	shared.mu.Unlock()
	if listeners != beforeListeners {
		t.Fatalf("an unbounded writer must not register a listener on the default budget: before=%d after=%d", beforeListeners, listeners)
	}
}

// The budget's eviction callback must not keep the writer alive: the budget
// lives for the whole process, so a strong reference would pin every writer
// ever created.
func TestBudgetListenerDoesNotPinWriter(t *testing.T) {
	budget := NewMemoryBudget(1 << 20)
	writer := NewJSONLSessionWriterWithBudget(NewFileStore(t.TempDir()), budget)
	if _, err := writer.Append(context.Background(), "fs-weak", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-weak"},
		Payload:     map[string]any{"text": "0123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Replay(context.Background(), "fs-weak"); err != nil {
		t.Fatal(err)
	}
	key := writer.budgetKey("fs-weak")
	writer = nil
	runtime.GC()
	runtime.GC()
	// The listener resolves the writer weakly, so evicting after the writer is
	// gone must not panic and must release the charge.
	if freed := budget.Evict(key); freed == 0 {
		t.Fatal("the charge must still be releasable after the writer is gone")
	}
	if budget.Used() != 0 {
		t.Fatalf("used = %d, want 0", budget.Used())
	}
}

// The budget eviction listener must actually remove the writer's cached replay
// when a registration pushes the total over the limit; without the listener the
// budget would only be accounting.
func TestMemoryBudgetEvictionDropsWriterReplay(t *testing.T) {
	dir := t.TempDir()
	writer := NewJSONLSessionWriter(NewFileStore(dir))
	budget := NewMemoryBudget(1 << 20)
	writer.SetMemoryBudget(budget)
	ctx := context.Background()
	for _, id := range []string{"fs_one", "fs_two"} {
		if _, err := writer.Append(ctx, id, LayerFlow, SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: id},
			Payload:     map[string]any{"pad": string(make([]byte, 4096))},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Replay(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	writer.mu.Lock()
	_, oneCached := writer.replays["fs_one"]
	_, twoCached := writer.replays["fs_two"]
	writer.mu.Unlock()
	if !oneCached || !twoCached {
		t.Fatalf("both replays must be cached before the budget is tightened: one=%v two=%v", oneCached, twoCached)
	}
	// Shrink the limit so both replays no longer fit: the next registration
	// must evict the least recently used one.
	budget.mu.Lock()
	budget.limit = 5000
	budget.mu.Unlock()
	budget.Register(writer.budgetKey("fs_two"), 4096)
	writer.mu.Lock()
	_, oneCached = writer.replays["fs_one"]
	writer.mu.Unlock()
	if oneCached {
		t.Fatal("tightening the budget must drop the least recently used replay from the writer")
	}
	writer.mu.Lock()
	_, twoCached = writer.replays["fs_two"]
	writer.mu.Unlock()
	if !twoCached {
		t.Fatal("the newly registered replay must stay")
	}
}

func BenchmarkEstimateEventsBytes(b *testing.B) {
	events := make([]SessionEvent, 0, 100)
	for i := 0; i < 100; i++ {
		events = append(events, SessionEvent{
			Payload: map[string]any{"message": "x", "n": i, "nested": map[string]any{"a": "y"}},
		})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EstimateEventsBytes(events)
	}
}

// The eviction notification must not iterate the listener map outside the
// budget lock: a concurrent AddEvictListener / unlisten (Release) would race
// with that walk. Listeners are snapshotted under the lock and invoked after
// it is released, and a listener that was unregistered receives no further
// notification.
func TestMemoryBudgetListenerAddRemoveRacesWithEviction(t *testing.T) {
	budget := NewMemoryBudget(1 << 20)
	var wg sync.WaitGroup

	// Writers of listener registrations.
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for index := 0; index < 200; index++ {
				unlisten := budget.AddEvictListener(func(string) {})
				if index%2 == 0 {
					unlisten()
				}
			}
		}(worker)
	}

	// Writers of charges that drive evictions (and therefore notifications).
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for index := 0; index < 200; index++ {
				key := fmt.Sprintf("race-%d-%d", id, index%8)
				budget.Register(key, 128)
				budget.Touch(key)
				budget.Evict(fmt.Sprintf("race-%d-%d", (id+1)%4, index%8))
			}
		}(worker)
	}
	wg.Wait()

	if budget.Used() < 0 {
		t.Fatalf("used must never go negative, got %d", budget.Used())
	}
}

// A listener that unregisters itself receives no notification for a later
// eviction: the removal takes effect for the next snapshot.
func TestMemoryBudgetUnlistenStopsNotifications(t *testing.T) {
	budget := NewMemoryBudget(100)
	calls := 0
	unlisten := budget.AddEvictListener(func(string) { calls++ })
	if !budget.Register("a", 80) {
		t.Fatal("register a")
	}
	if calls != 0 {
		t.Fatalf("a fitting registration must not notify, got %d", calls)
	}
	if !budget.Register("b", 80) {
		t.Fatal("register b")
	}
	if calls != 1 {
		t.Fatalf("eviction must notify once, got %d", calls)
	}
	unlisten()
	if !budget.Register("c", 80) {
		t.Fatal("register c")
	}
	if calls != 1 {
		t.Fatalf("an unregistered listener must not be notified, got %d", calls)
	}
}

// A replayed event keeps the raw JSON of the large payload entries; that
// memory must be charged too, or the estimate sees half of a snapshot and the
// budget lets twice the limit stay resident.
func TestEstimateEventsBytesCoversRawPayloadBytes(t *testing.T) {
	files := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(files)
	ctx := context.Background()
	sessionID := "fs-raw-budget"
	pad := strings.Repeat("x", 200*1024)
	for index := 0; index < 20; index++ {
		if _, err := writer.Append(ctx, sessionID, LayerTeam, SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventTeamTurnEnded, FlowSessionID: sessionID,
				TeamTurnID: fmt.Sprintf("tt-%d", index),
			},
			Payload: map[string]any{
				"team_result": types.TeamTurnResult{
					Turn:  types.TeamTurn{ID: fmt.Sprintf("tt-%d", index)},
					Reply: pad,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	replay, err := writer.Replay(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(replay.Events) != 20 {
		t.Fatalf("events = %d, want 20", len(replay.Events))
	}

	// What the events actually retain: the decoded payload strings plus the
	// raw JSON kept for the large entries.
	var retained int64
	rawBytes := 0
	for _, event := range replay.Events {
		retained += estimateValueBytes(event.Payload)
		for key, raw := range event.payloadRaw {
			rawBytes++
			retained += int64(len(key)) + int64(len(raw))
		}
	}
	if rawBytes != 20 {
		t.Fatalf("raw payload entries = %d, want 20", rawBytes)
	}
	if retained < 20*200*1024 {
		t.Fatalf("corpus is smaller than expected: retained=%d", retained)
	}

	estimated := EstimateEventsBytes(replay.Events)
	ratio := float64(estimated) / float64(retained)
	if ratio < 0.95 || ratio > 1.05 {
		t.Fatalf("EstimateEventsBytes=%d, retained=%d, ratio=%.3f, want within [0.95, 1.05]", estimated, retained, ratio)
	}
}
