package sessionlist

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

func TestPruneArchivedEventsAndDeleteSessionIndex(t *testing.T) {
	root := t.TempDir()
	lines := []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-08T09:00:00Z","payload":{"session":{"id":"fs_old","flow_id":"default","status":"idle","updated_at":"2026-10-08T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-08T09:00:01Z","payload":{"input":"hello old"}}`,
	}
	writeSession(t, root, "fs_old", lines, nil)
	writeSession(t, root, "fs_new", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-12-20T09:00:00Z","payload":{"session":{"id":"fs_new","flow_id":"default","status":"idle","updated_at":"2026-12-20T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-12-20T09:00:01Z","payload":{"input":"hello new"}}`,
	}, nil)
	require.NoError(t, os.WriteFile(filepath.Join(root, SessionsDir, "fs_old", ArchiveMarker), []byte("2026-10-09T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, SessionsDir, "fs_new", ArchiveMarker), []byte("2026-12-21T00:00:00Z\n"), 0o644))

	store := storage.NewFileStore(root)
	_, err := ReindexSessions(store, SessionsDir)
	require.NoError(t, err)

	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	dry, err := PruneArchivedEvents(store, SessionsDir, cutoff, true)
	require.NoError(t, err)
	require.Equal(t, 1, dry.Sessions)
	require.Positive(t, dry.Events)
	require.True(t, dry.DryRun)

	applied, err := PruneArchivedEvents(store, SessionsDir, cutoff, false)
	require.NoError(t, err)
	require.Equal(t, 1, applied.Sessions)
	require.True(t, applied.Vacuumed)

	idx, err := openSessionIndex(store)
	require.NoError(t, err)
	defer func() { _ = idx.Close() }()
	var oldEvents, newEvents, oldSession, newSession int
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, "fs_old").Scan(&oldEvents))
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, "fs_new").Scan(&newEvents))
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE session_id = ?`, "fs_old").Scan(&oldSession))
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE session_id = ?`, "fs_new").Scan(&newSession))
	require.Zero(t, oldEvents)
	require.Positive(t, newEvents)
	require.Equal(t, 1, oldSession, "the session summary row stays after event pruning")
	require.Equal(t, 1, newSession)

	require.NoError(t, DeleteSessionIndex(store, "fs_new"))
	require.NoError(t, idx.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE session_id = ?`, "fs_new").Scan(&newSession))
	require.Zero(t, newSession)
}
