package eval

import (
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// EstimateFactsBytes must charge the derived facts without the timeline: the
// storage replay cache owns Events, and charging them here would count one
// session twice in the shared memory budget.
func TestEstimateFactsBytesSkipsTimeline(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{Type: types.EventAgentTurnStarted, FlowSessionID: "fs_big", FlowTurnID: "ft_big"},
			Payload:     map[string]any{"input": big},
		},
	}
	facts := factsFrom("fs_big", events, nil)

	timeline := storage.EstimateEventsBytes(events)
	charge := EstimateFactsBytes(facts)
	if timeline < 1<<20 {
		t.Fatalf("fixture timeline too small: %d", timeline)
	}
	if charge <= 0 {
		t.Fatalf("facts charge must be positive: %d", charge)
	}
	if charge >= timeline/4 {
		t.Fatalf("facts charge %d must be far below the timeline charge %d", charge, timeline)
	}
	if EstimateFactsBytes(nil) != 0 {
		t.Fatal("nil facts must charge zero")
	}
}

// A FileFactSource built over an existing writer must reuse that writer's
// replay cache and budget charge: reading through the source must not add a
// second timeline charge for the same session.
func TestFactSourceWithWriterSharesReplayCharge(t *testing.T) {
	budget := storage.NewMemoryBudget(1 << 20)
	files := storage.NewFileStore(t.TempDir())
	sessionID := "fs-fact-shared"
	writer := storage.NewJSONLSessionWriterWithBudget(files, budget)
	if _, err := writer.Append(ctx(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload:     map[string]any{"text": strings.Repeat("a", 4096)},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := writer.Replay(ctx(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	writerCharge := budget.Used()
	if writerCharge <= 0 {
		t.Fatalf("writer replay must be charged: used=%d", writerCharge)
	}

	source := NewFileFactSourceWithWriter(files, writer)
	events, err := source.Events(ctx(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if budget.Used() != writerCharge {
		t.Fatalf("sharing the writer must not add a second charge: before=%d after=%d", writerCharge, budget.Used())
	}
	source.Release()
	if budget.Used() != 0 {
		t.Fatalf("Release must give the shared writer's charge back: used=%d", budget.Used())
	}
}
