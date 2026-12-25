package eval

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func ctx() context.Context { return context.Background() }

func TestPayloadAsMatchesJSONDecode(t *testing.T) {
	payload := map[string]any{"session": map[string]any{"id": "fs-1", "status": "idle"}}
	got, ok := payloadAs[types.FlowSession](payload, "session")
	require.True(t, ok)
	require.Equal(t, "fs-1", got.ID)
	require.Equal(t, types.SessionIdle, got.Status)

	// Already typed value: no round trip.
	typed := types.FlowSession{ID: "fs-typed", Status: types.SessionRunning}
	payload["session"] = typed
	got, ok = payloadAs[types.FlowSession](payload, "session")
	require.True(t, ok)
	require.Equal(t, typed, got)

	// Raw JSON.
	payload["session"] = json.RawMessage(`{"id":"fs-raw","status":"completed"}`)
	got, ok = payloadAs[types.FlowSession](payload, "session")
	require.True(t, ok)
	require.Equal(t, "fs-raw", got.ID)

	// Missing key answers false without panicking.
	if _, ok := payloadAs[types.FlowSession](payload, "absent"); ok {
		t.Fatal("missing key must answer false")
	}
}

func BenchmarkPayloadAsTyped(b *testing.B) {
	payload := map[string]any{"session": types.FlowSession{ID: "fs-1", Status: types.SessionIdle}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = payloadAs[types.FlowSession](payload, "session")
	}
}

func BenchmarkPayloadAsMap(b *testing.B) {
	payload := map[string]any{"session": map[string]any{"id": "fs-1", "status": "idle"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = payloadAs[types.FlowSession](payload, "session")
	}
}

// The event path must decode the original bytes for the large payload entries
// and fall back to the decoded map only when no bytes were kept: re-encoding
// the map is what made every read of a big snapshot cost a full decode again.
func TestPayloadAsEventUsesRawBytesWhenPresent(t *testing.T) {
	event := storage.SessionEvent{
		Payload: map[string]any{"team_result": "poisoned map"},
	}
	// Build the event through a replay so it carries the raw bytes, then
	// poison the decoded map: the result must come from the bytes.
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	if _, err := writer.Append(ctx(), "fs-eval-raw", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, FlowSessionID: "fs-eval-raw", TeamTurnID: "tt-2"},
		Payload:     map[string]any{"team_result": types.TeamTurnResult{Turn: types.TeamTurn{ID: "tt-2"}, Reply: "from raw"}},
	}); err != nil {
		t.Fatal(err)
	}
	replay, err := writer.Replay(ctx(), "fs-eval-raw")
	require.NoError(t, err)
	require.Len(t, replay.Events, 1)
	replay.Events[0].Payload["team_result"] = "poisoned map"

	result, ok := payloadAsEvent[types.TeamTurnResult](replay.Events[0], "team_result")
	require.True(t, ok)
	require.Equal(t, "from raw", result.Reply, "the raw bytes must win over the decoded map")

	// Without raw bytes, the map path answers the same shape.
	event.Payload["team_result"] = map[string]any{"reply": "from map"}
	fromMap, ok := payloadAsEvent[types.TeamTurnResult](event, "team_result")
	require.True(t, ok)
	require.Equal(t, "from map", fromMap.Reply)
}

// A transient fact source must not attach itself to the process-wide budget:
// its writer would be pinned by the budget's listener for the rest of the run.
// A long-lived source that opts in charges the caller's budget and gives it
// back on Release.
func TestFactSourceBudgetOptInAndRelease(t *testing.T) {
	shared := storage.DefaultMemoryBudget()
	beforeUsed := shared.Used()

	// Unbudgeted: the shared default budget stays untouched even after a replay.
	files := storage.NewFileStore(t.TempDir())
	plainWriter := storage.NewJSONLSessionWriter(files)
	if _, err := plainWriter.Append(ctx(), "fs-fact-plain", storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-fact-plain"},
		Payload:     map[string]any{"text": "0123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	plain := NewFileFactSource(files)
	if _, err := plain.Events(ctx(), "fs-fact-plain"); err != nil {
		t.Fatal(err)
	}
	if shared.Used() != beforeUsed {
		t.Fatalf("an unbudgeted fact source must not charge the default budget: before=%d after=%d", beforeUsed, shared.Used())
	}

	budget := storage.NewMemoryBudget(1 << 20)
	source := NewFileFactSourceWithBudget(files, budget)
	if _, err := source.Events(ctx(), "fs-fact-plain"); err != nil {
		t.Fatal(err)
	}
	if budget.Used() <= 0 {
		t.Fatalf("the fact source replay must be charged to the budget: used=%d", budget.Used())
	}
	source.Release()
	if budget.Used() != 0 {
		t.Fatalf("Release must give the charge back: used=%d", budget.Used())
	}
}
