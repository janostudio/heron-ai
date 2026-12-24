package storage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// blockingReadStore stalls ReadFrom for one path pattern so a test can hold
// one session's cold replay inside the file read.
type blockingReadStore struct {
	*FileStoreImpl
	blockPath string
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (s *blockingReadStore) ReadFrom(path string, offset int64) ([]byte, error) {
	if strings.Contains(path, s.blockPath) {
		s.once.Do(func() { close(s.entered) })
		<-s.release
	}
	return s.FileStoreImpl.ReadFrom(path, offset)
}

func writeSessionLine(t *testing.T, root, sessionID string) {
	t.Helper()
	dir := filepath.Join(root, ".agents", "data", "sessions", sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	event := SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, Seq: 1, FlowSessionID: sessionID},
		Payload:     map[string]any{"input": "hello"},
	}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flow.jsonl"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReplayDoesNotBlockOtherSessions(t *testing.T) {
	root := t.TempDir()
	writeSessionLine(t, root, "fs_slow")
	writeSessionLine(t, root, "fs_fast")

	store := &blockingReadStore{
		FileStoreImpl: NewFileStore(root),
		blockPath:     "fs_slow",
		entered:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	writer := NewJSONLSessionWriter(store)

	slowDone := make(chan error, 1)
	go func() {
		_, err := writer.Replay(context.Background(), "fs_slow")
		slowDone <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("slow replay never reached ReadFrom")
	}

	type replayResult struct {
		replay *SessionReplay
		err    error
	}
	fastDone := make(chan replayResult, 1)
	go func() {
		replay, err := writer.Replay(context.Background(), "fs_fast")
		fastDone <- replayResult{replay: replay, err: err}
	}()
	select {
	case result := <-fastDone:
		if result.err != nil {
			t.Fatalf("fast replay: %v", result.err)
		}
		if result.replay == nil || len(result.replay.Events) != 1 {
			t.Fatalf("fast replay = %+v, want one event", result.replay)
		}
	case <-time.After(1 * time.Second):
		close(store.release)
		t.Fatal("fs_fast replay blocked behind fs_slow's replay")
	}
	close(store.release)
	if err := <-slowDone; err != nil {
		t.Fatalf("slow replay: %v", err)
	}
}
