package flow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// decodeValue must produce the same result as the old Marshal->Unmarshal path
// for already-decoded payloads, and skip the encoding for values that are
// already the target type or raw JSON.
func TestDecodeValueMatchesJSONRoundTrip(t *testing.T) {
	cases := []any{
		map[string]any{"id": "fs-1", "flow_id": "flow", "status": "idle"},
		map[string]any{"id": "fs-2", "status": "running", "title": "T"},
	}
	for _, raw := range cases {
		var want types.FlowSession
		data, err := json.Marshal(raw)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &want))

		var got types.FlowSession
		require.NoError(t, decodeValue(raw, &got))
		require.Equal(t, want, got)
	}

	// Already the target type: no JSON round trip needed.
	typed := types.FlowSession{ID: "fs-typed", Status: types.SessionIdle}
	var got types.FlowSession
	require.NoError(t, decodeValue(typed, &got))
	require.Equal(t, typed, got)

	// Raw JSON bytes decode directly.
	raw := json.RawMessage(`{"id":"fs-raw","status":"completed"}`)
	var fromRaw types.FlowSession
	require.NoError(t, decodeValue(raw, &fromRaw))
	require.Equal(t, "fs-raw", fromRaw.ID)
	require.Equal(t, types.SessionCompleted, fromRaw.Status)
}

func TestDecodeValueIgnoresBadPayloadLikeBefore(t *testing.T) {
	var got types.FlowSession
	require.Error(t, decodeValue(map[string]any{"id": []int{1}}, &got))
}

func BenchmarkDecodeValueTyped(b *testing.B) {
	value := types.FlowSession{ID: "fs-1", Status: types.SessionIdle}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var got types.FlowSession
		_ = decodeValue(value, &got)
	}
}

func BenchmarkDecodeValueMap(b *testing.B) {
	value := map[string]any{"id": "fs-1", "flow_id": "flow", "status": "idle"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var got types.FlowSession
		_ = decodeValue(value, &got)
	}
}

// countingValue records whether decodeValue had to go through json.Marshal to
// reach the target: the fast path must call Unmarshal on the raw bytes instead.
type countingValue struct {
	ID   string `json:"id"`
	seen *int
}

func (c countingValue) MarshalJSON() ([]byte, error) {
	if c.seen != nil {
		*c.seen++
	}
	type plain countingValue
	return json.Marshal(plain{ID: c.ID})
}

func TestDecodeValueFastPathSkipsMarshal(t *testing.T) {
	raw := json.RawMessage(`{"id":"fs-raw"}`)
	marshals := 0
	var got countingValue
	require.NoError(t, decodeValue(raw, &got))
	require.Equal(t, "fs-raw", got.ID)
	require.Zero(t, marshals)

	// A value already carrying the target type is copied directly.
	typed := countingValue{ID: "fs-typed", seen: &marshals}
	var fromTyped countingValue
	require.NoError(t, decodeValue(typed, &fromTyped))
	require.Equal(t, "fs-typed", fromTyped.ID)
	require.Zero(t, marshals, "an already-typed value must not be re-marshaled")

	// A map payload still decodes correctly (this is the only path that marshals).
	var fromMap types.FlowSession
	require.NoError(t, decodeValue(map[string]any{"id": "fs-map", "status": "idle"}, &fromMap))
	require.Equal(t, "fs-map", fromMap.ID)
}

// json.Marshal is what the old path did on every read: re-encoding the whole
// decoded team_result map before unmarshaling it again. A replayed event keeps
// the original bytes for that entry, and decodePayloadValue must decode them
// directly - proving it does not touch the decoded map at all.
func TestDecodePayloadValueUsesRawBytesWithoutMarshal(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	ctx := context.Background()
	if _, err := writer.Append(ctx, "fs-decode-raw", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, FlowSessionID: "fs-decode-raw", TeamTurnID: "tt-1"},
		Payload: map[string]any{
			"team_result": types.TeamTurnResult{Turn: types.TeamTurn{ID: "tt-1", TeamID: "dev"}, Reply: "done"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	replay, err := writer.Replay(ctx, "fs-decode-raw")
	require.NoError(t, err)
	require.Len(t, replay.Events, 1)
	event := replay.Events[0]
	// Poison the decoded map: the result must come from the kept bytes.
	event.Payload["team_result"] = "not a team result"

	var result types.TeamTurnResult
	require.NoError(t, decodePayloadValue(event, "team_result", &result))
	require.Equal(t, "tt-1", result.Turn.ID, "the raw bytes must be decoded, not the poisoned map")
	require.Equal(t, "done", result.Reply)

	// Without raw bytes the map is the only source, and a garbage map fails
	// the same way decodeValue did before.
	bare := storage.SessionEvent{Payload: map[string]any{"team_result": "not a team result"}}
	require.Error(t, decodePayloadValue(bare, "team_result", &result))
}

// A replay must keep the original bytes of the large payload entries so the
// read path never has to re-encode them.
func TestReplayKeepsRawPayloadBytesForLargeEntries(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	ctx := context.Background()
	if _, err := writer.Append(ctx, "fs-raw-payload", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, FlowSessionID: "fs-raw-payload", TeamTurnID: "tt-1"},
		Payload: map[string]any{
			"team_result": types.TeamTurnResult{Turn: types.TeamTurn{ID: "tt-1"}, Reply: "kept"},
			"small":       "value",
		},
	}); err != nil {
		t.Fatal(err)
	}
	replay, err := writer.Replay(ctx, "fs-raw-payload")
	require.NoError(t, err)
	require.Len(t, replay.Events, 1)

	raw, ok := replay.Events[0].RawPayload("team_result")
	require.True(t, ok, "team_result must keep its source bytes")
	require.Contains(t, string(raw), "kept")

	var result types.TeamTurnResult
	require.NoError(t, decodePayloadValue(replay.Events[0], "team_result", &result))
	require.Equal(t, "kept", result.Reply)

	// Entries not on the large list are not duplicated: their bytes are not
	// retained, and the decoded map stays the source.
	_, kept := replay.Events[0].RawPayload("small")
	require.False(t, kept, "only the large payload entries keep their raw bytes")
}
