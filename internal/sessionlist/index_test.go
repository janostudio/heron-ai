package sessionlist

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// countingStore records how often each file was read, which is how these tests
// tell "served from the index" apart from "parsed again".
type countingStore struct {
	storage.FileStore
	mu    sync.Mutex
	reads map[string]int
}

func (c *countingStore) Root() string {
	if rp, ok := c.FileStore.(interface{ Root() string }); ok {
		return rp.Root()
	}
	return ""
}

func (c *countingStore) Read(path string) ([]byte, error) {
	// The list reads sessions concurrently, so the tally needs the same care.
	c.mu.Lock()
	c.reads[path]++
	c.mu.Unlock()
	return c.FileStore.Read(path)
}

// Size and ReadFrom together are what FileReaderAt needs; without both the list
// falls back to reading every transcript, which is what this test is about.
func (c *countingStore) Size(path string) (int64, error) {
	if sizer, ok := c.FileStore.(storage.FileReaderAt); ok {
		return sizer.Size(path)
	}
	return 0, storage.ErrNotFound
}

func (c *countingStore) ReadFrom(path string, offset int64) ([]byte, error) {
	if reader, ok := c.FileStore.(storage.FileReaderAt); ok {
		return reader.ReadFrom(path, offset)
	}
	return nil, storage.ErrNotFound
}

func (c *countingStore) flowReads(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[filepath.Join(SessionsDir, id, "flow.jsonl")]
}

func seedArchivedAndActive(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeSession(t, root, "fs_active", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_active","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"查主分支"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{}}`,
	}, nil)
	writeSession(t, root, "fs_archived", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-08T09:00:00Z","payload":{"session":{"id":"fs_archived","flow_id":"default","status":"idle","updated_at":"2026-10-08T09:00:00Z"}}}`,
	}, nil)
	require.NoError(t, os.WriteFile(filepath.Join(root, SessionsDir, "fs_archived", ArchiveMarker), nil, 0644))
	return root
}

func TestListServesUnchangedSessionsFromTheIndex(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}

	first, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.Positive(t, store.flowReads("fs_active"), "the first list has nothing cached to go on")

	second, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, second, 2)
	assert.Equal(t, 1, store.flowReads("fs_active"), "an unchanged log is not parsed again")
	assert.Equal(t, first[0].ID, second[0].ID, "the order does not change either")
}

func TestListReparsesWhenTheLogGrows(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}
	_, err := List(store, SessionsDir)
	require.NoError(t, err)

	writeLines(t, filepath.Join(root, SessionsDir, "fs_active", "flow.jsonl"), []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_active","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"查主分支"}}`,
		`{"seq":3,"type":"session.turn.started","created_at":"2026-10-09T09:05:00Z","payload":{"input":"再看一次"}}`,
	})

	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	assert.Equal(t, 2, store.flowReads("fs_active"), "a log that grew is read again")
	for _, session := range sessions {
		if session.ID == "fs_active" {
			assert.Equal(t, 2, session.Turns)
		}
	}
}

func TestListActiveSkipsArchivedWithoutReadingThem(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}

	sessions, err := ListActive(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "fs_active", sessions[0].ID)
	assert.Zero(t, store.flowReads("fs_archived"), "an archived transcript is not parsed at all")
}

func TestListReflectsArchiveWithoutReparsing(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}
	_, err := List(store, SessionsDir)
	require.NoError(t, err)

	// Un-archiving goes through the API, which updates the index: the list trusts
	// that entry rather than looking at the marker, because an archived
	// conversation cannot gain events and a stat per archived session is exactly
	// the cost this removes.
	require.NoError(t, os.Remove(filepath.Join(root, SessionsDir, "fs_archived", ArchiveMarker)))
	SetArchived(store, "fs_archived", false)
	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)

	found := false
	for _, session := range sessions {
		if session.ID == "fs_archived" {
			found = true
			assert.False(t, session.Archived, "un-archiving is a marker change, not a reparse")
		}
	}
	require.True(t, found)
	assert.Equal(t, 1, store.flowReads("fs_archived"), "the transcript was not read again")
}

func TestListActiveDoesNotDropArchivedEntriesFromTheIndex(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}

	// A filtered list must not rewrite the index with what it did not read.
	_, err := ListActive(store, SessionsDir)
	require.NoError(t, err)
	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, 1, store.flowReads("fs_archived"),
		"the archived session is summarized once, not on every request")
}

// Startup only restores what could still owe work. A conversation that ended
// normally is history: reading it back to find that out is the cost this
// function exists to avoid.
func TestListPendingReturnsOnlyUnfinishedSessions(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_done", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_done","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"查主分支"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{}}`,
	}, nil)
	writeSession(t, root, "fs_running", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:01:00Z","payload":{"session":{"id":"fs_running","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:01:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:01:01Z","payload":{"input":"还在跑"}}`,
	}, nil)

	sessions, err := ListPending(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "fs_running", sessions[0].ID)
	assert.Equal(t, StateRunning, sessions[0].State)
}

// Archiving is the moment a conversation stops changing, so the list stops
// looking at it: an archived entry is answered from the index alone.
func TestListDoesNotReadArchivedSessionsAfterTheyAreMarked(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}
	_, err := List(store, SessionsDir)
	require.NoError(t, err)

	before := store.flowReads("fs_archived")
	require.Positive(t, before, "the first list had to summarize it")

	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, before, store.flowReads("fs_archived"),
		"an archived conversation is not read again")
}

// Archiving through the API updates the index, so the change is visible to the
// next list without touching the directory.
func TestSetArchivedUpdatesTheIndexInPlace(t *testing.T) {
	root := seedArchivedAndActive(t)
	store := &countingStore{FileStore: storage.NewFileStore(root), reads: map[string]int{}}
	_, err := List(store, SessionsDir)
	require.NoError(t, err)

	SetArchived(store, "fs_active", true)
	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)

	archived := 0
	for _, session := range sessions {
		if session.Archived {
			archived++
		}
	}
	assert.Equal(t, 2, archived, "both sessions now read as archived")
	assert.Equal(t, 1, store.flowReads("fs_active"),
		"archiving did not re-read the transcript")
}

// An archived conversation keeps its log compressed. Its row still has to show a
// title and a turn count — reporting it as an empty conversation is what a reader
// sees as "the archive lost my history".
func TestListSummarizesAPackedSession(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_packed", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_packed","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"压缩后的标题"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{}}`,
	}, nil)
	store := storage.NewFileStore(root)
	require.NoError(t, os.WriteFile(filepath.Join(root, SessionsDir, "fs_packed", ArchiveMarker), nil, 0644))
	require.NoError(t, storage.PackLayer(store, filepath.Join(SessionsDir, "fs_packed", "flow.jsonl")))

	sessions, err := List(store, SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "压缩后的标题", sessions[0].Title)
	assert.Equal(t, 1, sessions[0].Turns)
	assert.True(t, sessions[0].Archived)
}
