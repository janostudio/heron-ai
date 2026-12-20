package sessionlist

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

func TestSearchEventsIndexesChatContentAndUpdatesIncrementally(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_alpha", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-12-01T10:00:00Z","payload":{"session":{"id":"fs_alpha","flow_id":"default","status":"idle","updated_at":"2026-12-01T10:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-12-01T10:00:01Z","payload":{"input":"排查支付重试失败"}}`,
	}, []string{
		`{"seq":3,"type":"session.agent_turn.completed","created_at":"2026-12-01T10:00:02Z","payload":{"call_result":{"reply":"idempotency key mismatch"}}}`,
	})
	store := storage.NewFileStore(root)

	result, err := SearchEvents(store, SessionsDir, "idempotency", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	hit := result.Hits[0]
	assert.Equal(t, "fs_alpha", hit.SessionID)
	assert.Equal(t, "team", hit.Layer)
	assert.Equal(t, int64(3), hit.Seq)
	assert.Contains(t, hit.Snippet, "idempotency")
	require.True(t, store.Exists(IndexDBPath), "the derived SQLite index must be persisted")

	// Chinese queries work through overlapping Han bigrams.
	result, err = SearchEvents(store, SessionsDir, "支付", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	assert.Equal(t, int64(2), result.Hits[0].Seq)

	result, err = SearchEvents(store, SessionsDir, "idempotency", "fs_other", 0)
	require.NoError(t, err)
	assert.Empty(t, result.Hits)

	// Appending an event changes the file size and triggers an incremental re-index.
	writeLines(t, filepath.Join(root, SessionsDir, "fs_alpha", "flow.jsonl"), []string{
		`{"seq":1,"type":"session.created","created_at":"2026-12-01T10:00:00Z","payload":{"session":{"id":"fs_alpha","flow_id":"default","status":"idle","updated_at":"2026-12-01T10:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-12-01T10:00:01Z","payload":{"input":"排查支付重试失败"}}`,
		`{"seq":4,"type":"session.turn.started","created_at":"2026-12-01T10:05:00Z","payload":{"input":"refund workflow"}}`,
	})
	result, err = SearchEvents(store, SessionsDir, "refund", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	assert.Equal(t, int64(4), result.Hits[0].Seq)
}

func TestReindexSessionsRebuildsFromLogs(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_beta", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-12-02T10:00:00Z","payload":{"session":{"id":"fs_beta","flow_id":"default","status":"idle","updated_at":"2026-12-02T10:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-12-02T10:00:01Z","payload":{"input":"check cargo deploy"}}`,
	}, nil)
	store := storage.NewFileStore(root)

	stats, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)
	assert.True(t, stats.Rebuilt)
	assert.Equal(t, 1, stats.Sessions)
	assert.Equal(t, 2, stats.Events)
	assert.Positive(t, stats.Terms)

	// Deleting the derived database loses nothing: search rebuilds it from JSONL.
	require.NoError(t, os.Remove(filepath.Join(root, IndexDBPath)))
	result, err := SearchEvents(store, SessionsDir, "cargo", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	assert.Equal(t, "fs_beta", result.Hits[0].SessionID)
}

func TestSessionIndexSignaturesPackedArchives(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_packed", []string{
		`{"seq":1,"type":"session.turn.started","created_at":"2026-12-03T10:00:00Z","payload":{"input":"original packed term"}}`,
	}, nil)
	store := storage.NewFileStore(root)
	flowPath := filepath.Join(root, SessionsDir, "fs_packed", "flow.jsonl")
	require.NoError(t, storage.PackLayer(store, SessionsDir+"/fs_packed/flow.jsonl"))

	result, err := SearchEvents(store, SessionsDir, "original", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)

	// Replace the packed archive with different content: the signature must
	// change even though the plain jsonl is still absent.
	writeLines(t, flowPath, []string{
		`{"seq":1,"type":"session.turn.started","created_at":"2026-12-03T10:00:01Z","payload":{"input":"replacement packed term"}}`,
	})
	require.NoError(t, storage.PackLayer(store, SessionsDir+"/fs_packed/flow.jsonl"))

	result, err = SearchEvents(store, SessionsDir, "original", "", 0)
	require.NoError(t, err)
	assert.Empty(t, result.Hits)
	result, err = SearchEvents(store, SessionsDir, "replacement", "", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
}

func TestSearchEventsWithSessionFilterIndexesOnlyThatSession(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_alpha", []string{
		`{"seq":1,"type":"session.turn.started","created_at":"2026-12-04T10:00:00Z","payload":{"input":"alpha needle"}}`,
	}, nil)
	writeSession(t, root, "fs_beta", []string{
		`{"seq":1,"type":"session.turn.started","created_at":"2026-12-04T10:00:01Z","payload":{"input":"beta needle"}}`,
	}, nil)
	store := storage.NewFileStore(root)

	result, err := SearchEvents(store, SessionsDir, "needle", "fs_alpha", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	assert.Equal(t, "fs_alpha", result.Hits[0].SessionID)

	idx, err := openSessionIndex(store)
	require.NoError(t, err)
	var indexed int
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM event_state`).Scan(&indexed))
	require.NoError(t, idx.Close())
	assert.Equal(t, 1, indexed, "a scoped search must not index every session")

	// The filter is a narrowing, not a permanent exclusion: searching another
	// session picks it up on demand.
	result, err = SearchEvents(store, SessionsDir, "needle", "fs_beta", 0)
	require.NoError(t, err)
	require.Len(t, result.Hits, 1)
	assert.Equal(t, "fs_beta", result.Hits[0].SessionID)
}
