package sessionlist

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
)

func writeIndexTestSession(t *testing.T, root string, events ...map[string]any) {
	t.Helper()
	dir := filepath.Join(root, ".agents", "data", "sessions", "fs_a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "flow.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	for index, event := range events {
		if _, ok := event["seq"]; !ok {
			event["seq"] = index + 1
		}
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListDegradesWhenIndexWriteLocked(t *testing.T) {
	root := t.TempDir()
	fs := storage.NewFileStore(root)
	writeIndexTestSession(t, root, map[string]any{
		"type":       "session.created",
		"created_at": "2026-12-24T08:00:00Z",
		"payload": map[string]any{"session": map[string]any{
			"id": "fs_a", "status": "idle", "title": "first",
			"created_at": "2026-12-24T08:00:00Z", "updated_at": "2026-12-24T08:00:00Z",
		}},
	})
	sessions, err := List(fs, SessionsDir)
	if err != nil || len(sessions) != 1 || sessions[0].Title != "first" {
		t.Fatalf("warm list = %+v, err=%v", sessions, err)
	}

	// Hold the SQLite write lock like a long CLI reindex/search does.
	db, err := sql.Open("sqlite", filepath.Join(root, filepath.FromSlash(IndexDBPath)))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 0;`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = db.Exec(`ROLLBACK`)
		_ = db.Close()
	}()

	// Change the session so the cached summary is stale and must be upserted.
	writeIndexTestSession(t, root,
		map[string]any{
			"type": "session.created", "created_at": "2026-12-24T08:00:00Z",
			"payload": map[string]any{"session": map[string]any{
				"id": "fs_a", "status": "idle", "title": "first",
				"created_at": "2026-12-24T08:00:00Z", "updated_at": "2026-12-24T08:00:00Z",
			}},
		},
		map[string]any{
			"type": "session.updated", "created_at": "2026-12-24T08:01:00Z",
			"payload": map[string]any{"session": map[string]any{
				"id": "fs_a", "status": "idle", "title": "changed",
				"created_at": "2026-12-24T08:00:00Z", "updated_at": "2026-12-24T08:01:00Z",
			}},
		},
	)
	start := time.Now()
	sessions, err = List(fs, SessionsDir)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("list must survive a locked index: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("list waited %v for the index write lock; want <= ~300ms busy timeout", elapsed)
	}
	if len(sessions) != 1 || sessions[0].Title != "changed" {
		t.Fatalf("list = %+v, want fresh row read from disk", sessions)
	}
}
