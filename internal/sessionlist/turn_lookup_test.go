package sessionlist

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func appendFlow(t *testing.T, writer *storage.JSONLSessionWriter, sessionID, eventType, turnID string, payload map[string]any) {
	t.Helper()
	_, err := writer.Append(context.Background(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID},
		Payload:     payload,
	})
	require.NoError(t, err)
}

// session_state carries the interrupted flag and the turn range the derived
// index promises, and both follow the log as it grows.
func TestDerivedSessionStateAndTurnRange(t *testing.T) {
	root := t.TempDir()
	store := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriter(store)
	const id = "fs_derived_state"
	appendFlow(t, writer, id, types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: id, FlowID: "demo", Status: types.SessionIdle},
	})
	appendFlow(t, writer, id, types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "问"})
	_, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)

	state, ok := SessionStateFor(store, id)
	require.True(t, ok, "a synced session has a derived state row")
	require.True(t, state.Interrupted, "an unfinished turn is interrupted in the index")
	require.Equal(t, int64(2), state.LastSeq)
	require.Equal(t, 1, state.Turns)

	rng, ok := TurnRangeFor(store, id, "ft_1")
	require.True(t, ok)
	require.Equal(t, int64(2), rng.FirstSeq)
	require.Equal(t, int64(2), rng.LastSeq)
	require.Equal(t, "ft_1", rng.Root)

	// The turn ends: the state settles and the range covers the new event.
	appendFlow(t, writer, id, types.EventFlowTurnEnded, "ft_1", map[string]any{"awaiting": "user"})
	// The index is stale until it is re-synced: a stale index must not answer.
	_, ok = TurnRangeFor(store, id, "ft_1")
	require.False(t, ok, "a stale index does not answer as ready")
	_, ok = SessionStateFor(store, id)
	require.False(t, ok)

	_, err = ReindexSessions(store, SessionsDir)
	require.NoError(t, err)
	state, ok = SessionStateFor(store, id)
	require.True(t, ok)
	require.False(t, state.Interrupted)
	require.Equal(t, string(StateDone), state.Status)
	rng, ok = TurnRangeFor(store, id, "ft_1")
	require.True(t, ok)
	require.Equal(t, int64(3), rng.LastSeq)

	// A turn the index does not know is a miss, not an empty range.
	_, ok = TurnRangeFor(store, id, "ft_unknown")
	require.False(t, ok)
}

// The index row agrees field by field with the folding path it replaces.
func TestDerivedSessionStateMatchesFold(t *testing.T) {
	root := t.TempDir()
	store := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriter(store)
	const id = "fs_derived_fold"
	appendFlow(t, writer, id, types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: id, FlowID: "demo", Status: types.SessionIdle},
	})
	appendFlow(t, writer, id, types.EventFlowTurnStarted, "ft_1", map[string]any{"input": "第一问"})
	appendFlow(t, writer, id, types.EventFlowTurnEnded, "ft_1", map[string]any{"awaiting": "user", "reply": "答"})
	_, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)

	folded, ok := ReadOne(store, SessionsDir, id)
	require.True(t, ok)
	state, ok := SessionStateFor(store, id)
	require.True(t, ok)
	require.Equal(t, folded.LatestSeq, state.LastSeq)
	require.Equal(t, string(folded.State), state.Status)
	require.Equal(t, folded.Turns, state.Turns)
	require.Equal(t, folded.Tokens, state.Tokens)

	// Removing the index makes the list fall back to the same row.
	for _, name := range []string{"sessions.db", "sessions.db-wal", "sessions.db-shm"} {
		_ = os.Remove(filepath.Join(root, filepath.FromSlash(IndexDBPath[:len(IndexDBPath)-len("sessions.db")]+name)))
	}
	again, ok := ReadOne(store, SessionsDir, id)
	require.True(t, ok)
	require.Equal(t, folded, again, "the folding path answers the same row without the index")
}
