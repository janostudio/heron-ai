package sessionlist

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The derived tables carry what the live fold says: a turn row per user-visible
// turn and a session row matching readSession.
func TestDerivedIndexMatchesLiveFold(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_derived", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_derived","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","flow_turn_id":"ft_1","payload":{"input":"第一问"}}`,
		`{"seq":3,"type":"session.agent.model_response","created_at":"2026-10-09T09:00:02Z","flow_turn_id":"ft_1","payload":{"model":"gpt-4o"}}`,
		`{"seq":4,"type":"session.turn.ended","created_at":"2026-10-09T09:00:03Z","flow_turn_id":"ft_1","payload":{"awaiting":"user"}}`,
	}, []string{
		`{"seq":5,"type":"session.agent_turn.completed","payload":{"call_result":{"usage":{"total_tokens":120}}}}`,
	})
	store := storage.NewFileStore(root)
	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	live := sessions[0]

	idx, err := openSessionIndex(store)
	require.NoError(t, err)
	defer func() { _ = idx.Close() }()
	require.NoError(t, idx.syncEvents(context.Background(), store, SessionsDir, ""))

	turnRows, err := idx.db.Query(`SELECT turn_id, root, first_seq, last_seq, awaiting, event_count FROM turn_index WHERE session_id = ?`, "fs_derived")
	require.NoError(t, err)
	require.True(t, turnRows.Next(), "a turn row is written for the user turn")
	var turnID, turnRoot, awaiting string
	var first, last int64
	var count int
	require.NoError(t, turnRows.Scan(&turnID, &turnRoot, &first, &last, &awaiting, &count))
	// MaxOpenConns is 1: the rows cursor must be closed before the next query.
	require.NoError(t, turnRows.Close())
	assert.Equal(t, "ft_1", turnID)
	assert.Equal(t, "ft_1", turnRoot)
	assert.Equal(t, int64(2), first)
	assert.Equal(t, int64(4), last)
	assert.Equal(t, "user", awaiting)
	assert.Equal(t, 3, count)

	var lastSeq, tokens int64
	var status string
	var turns int
	err = idx.db.QueryRow(`SELECT last_seq, status, tokens, turns FROM session_state WHERE session_id = ?`, "fs_derived").
		Scan(&lastSeq, &status, &tokens, &turns)
	require.NoError(t, err)
	assert.Equal(t, live.LatestSeq, lastSeq)
	assert.Equal(t, string(live.State), status)
	assert.Equal(t, int(live.Turns), turns)
	assert.Equal(t, live.Tokens, tokens)
}

// A directory holding one old-format session (no v2 marker, no index) and one
// new-format session lists both, with no duplicate and no missing row.
func TestMixedLayoutsListConsistent(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_old", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_old","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"旧会话"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{}}`,
	}, nil)
	// A new-format session created through the writer (v2 marker + index).
	store := storage.NewFileStore(root)
	writer := storage.NewJSONLSessionWriter(store)
	ctx := context.Background()
	_, err := writer.Append(ctx, "fs_new", storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs_new"},
		Payload:     map[string]any{"session": types.FlowSession{ID: "fs_new", FlowID: "default", Status: types.SessionIdle}},
	})
	require.NoError(t, err)
	_, err = writer.Append(ctx, "fs_new", storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: "fs_new", FlowTurnID: "ft_1"},
		Payload:     map[string]any{"input": "新会话"},
	})
	require.NoError(t, err)

	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	ids := map[string]bool{}
	for _, session := range sessions {
		ids[session.ID] = true
	}
	assert.True(t, ids["fs_old"])
	assert.True(t, ids["fs_new"])

	res, err := SearchEvents(store, SessionsDir, "会话", "", 20)
	require.NoError(t, err)
	seen := map[string]int{}
	for _, hit := range res.Hits {
		seen[hit.SessionID]++
	}
	assert.Equal(t, 1, seen["fs_old"], "the old session is indexed once")
	assert.Equal(t, 1, seen["fs_new"], "the new session is indexed once")
}
