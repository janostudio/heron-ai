package sessionlist

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func appendLayerEvent(t *testing.T, writer *storage.JSONLSessionWriter, sessionID string, layer storage.EventLayer, event storage.SessionEvent) {
	t.Helper()
	event.FlowSessionID = sessionID
	_, err := writer.Append(context.Background(), sessionID, layer, event)
	require.NoError(t, err)
}

func derivedSeed(t *testing.T) (*storage.FileStoreImpl, *storage.JSONLSessionWriter, string) {
	t.Helper()
	store := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(store)
	const id = "fs_layer_ready"
	appendFlow(t, writer, id, types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: id, FlowID: "demo", Status: types.SessionIdle},
	})
	appendFlow(t, writer, id, types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "问"})
	appendFlow(t, writer, id, types.EventFlowTurnEnded, "ft_1", map[string]any{"awaiting": "user", "reply": "答"})
	_, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)
	return store, writer, id
}

// The readiness check covers all three layers: a team-layer or agent-layer
// append (with flow.jsonl untouched) makes the index stale, so the callers fall
// back to the folding path instead of reading an outdated derived row.
func TestDerivedIndexReadyCoversAllLayers(t *testing.T) {
	t.Run("all three unchanged: the index answers", func(t *testing.T) {
		store, _, id := derivedSeed(t)
		_, ok := SessionStateFor(store, id)
		require.True(t, ok)
		_, ok = TurnRangeFor(store, id, "ft_1")
		require.True(t, ok)
	})

	t.Run("team layer appended: the index is stale", func(t *testing.T) {
		store, writer, id := derivedSeed(t)
		appendLayerEvent(t, writer, id, storage.LayerTeam, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventTeamTurnStarted, FlowTurnID: "ft_1",
				TeamSessionID: id + ":worker:1", TeamTurnID: "tt_1", TeamID: "worker",
			},
			Payload: map[string]any{"input": "dispatch"},
		})
		_, ok := SessionStateFor(store, id)
		require.False(t, ok, "a team-layer append invalidates the derived index")
		_, ok = TurnRangeFor(store, id, "ft_1")
		require.False(t, ok)

		// Re-synced: the index answers again and the fold sees the unfinished team turn.
		_, err := ReindexSessions(store, SessionsDir)
		require.NoError(t, err)
		state, ok := SessionStateFor(store, id)
		require.True(t, ok)
		require.True(t, state.Interrupted, "an unfinished team turn is interrupted")
	})

	t.Run("agent layer appended: the index is stale", func(t *testing.T) {
		store, writer, id := derivedSeed(t)
		appendLayerEvent(t, writer, id, storage.LayerAgent, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventAgentTurnStarted, FlowTurnID: "ft_1",
				TeamSessionID: id + ":worker:1", TeamTurnID: "tt_1", CallTurnID: "tt_1:worker:call:1",
			},
			Payload: map[string]any{"input": "run"},
		})
		_, ok := SessionStateFor(store, id)
		require.False(t, ok, "an agent-layer append invalidates the derived index")
		_, ok = TurnRangeFor(store, id, "ft_1")
		require.False(t, ok)
	})
}

// The interrupted flag in the index follows the same rule the runtime's
// recovery status uses: an unfinished call or team turn counts even when every
// flow turn ended.
func TestDerivedSessionStateInterruptedCoversTeamAndCallLayers(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(store)
	const id = "fs_team_leftover"
	appendFlow(t, writer, id, types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: id, FlowID: "demo", Status: types.SessionIdle},
	})
	appendFlow(t, writer, id, types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "问"})
	appendFlow(t, writer, id, types.EventFlowTurnEnded, "ft_1", map[string]any{"awaiting": "user", "reply": "答"})
	appendLayerEvent(t, writer, id, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowTurnID: "ft_1",
			TeamSessionID: id + ":worker:1", TeamTurnID: "tt_1", TeamID: "worker",
		},
		Payload: map[string]any{"input": "dispatch"},
	})
	_, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)

	state, ok := SessionStateFor(store, id)
	require.True(t, ok)
	require.True(t, state.Interrupted, "a finished flow turn with an unfinished team turn is still interrupted")
	require.Equal(t, string(StateDone), state.Status)

	// Once the team turn completes, the session settles.
	appendLayerEvent(t, writer, id, storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnEnded, FlowTurnID: "ft_1",
			TeamSessionID: id + ":worker:1", TeamTurnID: "tt_1", TeamID: "worker",
		},
		Payload: map[string]any{"stop_reason": "end_turn"},
	})
	_, err = ReindexSessions(store, SessionsDir)
	require.NoError(t, err)
	state, ok = SessionStateFor(store, id)
	require.True(t, ok)
	require.False(t, state.Interrupted, "a completed team turn clears the interrupted flag")
}
