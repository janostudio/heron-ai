package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRunDeletesCheckpointOnTerminalTurn(t *testing.T) {
	store := &memoryCheckpointStore{}
	loop := NewTurnLoop(
		&mockModelProvider{responses: []types.ChatResponse{{Text: "done"}}},
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hi"}}},
	)
	loop.SetCheckpointStore(store)

	result, err := loop.Run(context.Background(), types.AgentConfig{Loop: types.LoopConfig{MaxRounds: 2}}, types.AgentRequest{
		AgentID: "assistant", AgentTurnID: "turn-terminal",
		ContextBlocks: []types.ContextBlock{{Kind: "input", Text: "hi"}},
	})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Empty(t, store.items, "a terminal turn leaves no resume checkpoint behind")
}

func TestPruneStaleCheckpointsDropsObsoleteAndExpired(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	store := &memoryCheckpointStore{items: map[string]types.AgentCheckpoint{
		"archived-running": {ID: "archived-running", FlowSessionID: "fs_archived", Status: types.TurnRunning, UpdatedAt: now},
		"archived-waiting": {ID: "archived-waiting", FlowSessionID: "fs_archived", Status: types.TurnWaitingInput, UpdatedAt: now},
		"live-old-running": {ID: "live-old-running", FlowSessionID: "fs_live", Status: types.TurnRunning, UpdatedAt: now.Add(-48 * time.Hour)},
		"live-old-waiting": {ID: "live-old-waiting", FlowSessionID: "fs_live", Status: types.TurnWaitingInput, UpdatedAt: now.Add(-48 * time.Hour)},
		"live-new-running": {ID: "live-new-running", FlowSessionID: "fs_live", Status: types.TurnRunning, UpdatedAt: now},
	}}
	removed, err := PruneStaleCheckpoints(context.Background(), store, func(id string) bool { return id == "fs_archived" }, 24*time.Hour, now)
	require.NoError(t, err)
	require.Equal(t, 3, removed)
	require.Contains(t, store.items, "live-old-waiting", "a waiting checkpoint on a live session is a resume point")
	require.Contains(t, store.items, "live-new-running")
	require.Len(t, store.items, 2)
}

func TestCheckpointStoreDeleteSession(t *testing.T) {
	store := NewFileCheckpointStore(storage.NewFileStore(t.TempDir()))
	ctx := context.Background()
	for _, cp := range []types.AgentCheckpoint{
		{ID: "a", FlowSessionID: "fs_a"},
		{ID: "b", FlowSessionID: "fs_b"},
	} {
		require.NoError(t, store.Save(ctx, cp))
	}
	removed, err := store.DeleteSession(ctx, "fs_a")
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, err = store.Load(ctx, "a")
	require.ErrorIs(t, err, ErrCheckpointNotFound)
	_, err = store.Load(ctx, "b")
	require.NoError(t, err)
}

func TestTranscriptDeleteSessionAndCompactWrite(t *testing.T) {
	root := t.TempDir()
	store := NewFileTranscriptStore(storage.NewFileStore(root))
	ctx := context.Background()
	for _, id := range []string{"fs_a:team:call", "fs_b:team:call"} {
		require.NoError(t, store.Save(ctx, types.AgentTranscript{
			ID:       id,
			Messages: []types.Message{{Role: "user", Content: "hello"}},
		}))
	}
	removed, err := store.DeleteSession(ctx, "fs_a")
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, err = store.Load(ctx, "fs_a:team:call")
	require.ErrorIs(t, err, ErrTranscriptNotFound)
	stored, err := store.Load(ctx, "fs_b:team:call")
	require.NoError(t, err)
	require.Equal(t, "fs_b:team:call", stored.ID)

	raw, readErr := os.ReadFile(filepath.Join(root, ".agents", "data", "sessions", "fs_b", "transcripts", "fs_b:team:call.json"))
	require.NoError(t, readErr)
	require.NotContains(t, string(raw), "\n  \"version\"", "transcripts are a compact cache, not pretty-printed")
}

func TestToolTaskStoreDeleteSessionAndPruneTerminal(t *testing.T) {
	store := NewFileToolTaskStore(storage.NewFileStore(t.TempDir()))
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tasks := []types.ToolTask{
		{ID: "t-a-completed", FlowSessionID: "fs_a", Status: types.ToolTaskCompleted, UpdatedAt: now.Add(-48 * time.Hour)},
		{ID: "t-a-running", FlowSessionID: "fs_a", Status: types.ToolTaskRunning, UpdatedAt: now.Add(-48 * time.Hour)},
		{ID: "t-b-completed-old", FlowSessionID: "fs_b", Status: types.ToolTaskCompleted, UpdatedAt: now.Add(-48 * time.Hour)},
		{ID: "t-b-completed-new", FlowSessionID: "fs_b", Status: types.ToolTaskCompleted, UpdatedAt: now},
	}
	for _, task := range tasks {
		require.NoError(t, store.Save(ctx, task))
	}
	removed, err := store.PruneTerminal(ctx, now.Add(-24*time.Hour))
	require.NoError(t, err)
	require.Equal(t, 2, removed)
	_, err = store.Load(ctx, "t-b-completed-old")
	require.Error(t, err)
	_, err = store.Load(ctx, "t-a-running")
	require.NoError(t, err)

	removed, err = store.DeleteSession(ctx, "fs_a")
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, err = store.Load(ctx, "t-a-completed")
	require.Error(t, err)
	_, err = store.Load(ctx, "t-a-running")
	require.Error(t, err)
	_, err = store.Load(ctx, "t-b-completed-new")
	require.NoError(t, err)
}

func TestSessionCleanerRemovesDerivedArtifactsOnlyForTargetSession(t *testing.T) {
	root := t.TempDir()
	files := storage.NewFileStore(root)
	ctx := context.Background()
	transcripts := NewFileTranscriptStore(files)
	checkpoints := NewFileCheckpointStore(files)
	tasks := NewFileToolTaskStore(files)

	for _, id := range []string{"fs_a", "fs_b"} {
		require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{ID: id + ":team:call"}))
		require.NoError(t, checkpoints.Save(ctx, types.AgentCheckpoint{ID: id + "-turn", FlowSessionID: id}))
		require.NoError(t, tasks.Save(ctx, types.ToolTask{ID: id + "-task", FlowSessionID: id, Status: types.ToolTaskCompleted}))
		dir := storage.EnsureSessionTmp(root, id)
		require.NotEmpty(t, dir)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644))
		stateDir := filepath.Join(root, ".agents/data/sessions", id, "agent-state", "worker")
		require.NoError(t, os.MkdirAll(stateDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(stateDir, "goal.md"), []byte("goal"), 0o644))
	}
	cleaner := &SessionCleaner{Files: files, Checkpoints: checkpoints, Transcripts: transcripts, Tasks: tasks}
	require.NoError(t, cleaner.CleanSession(ctx, "fs_a"))

	_, err := transcripts.Load(ctx, "fs_a:team:call")
	require.ErrorIs(t, err, ErrTranscriptNotFound)
	_, err = checkpoints.Load(ctx, "fs_a-turn")
	require.Error(t, err)
	_, err = tasks.Load(ctx, "fs_a-task")
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(root, ".agents/data/sessions/fs_a/tmp"))
	require.NoDirExists(t, filepath.Join(root, ".agents/data/sessions/fs_a/agent-state"))

	_, err = transcripts.Load(ctx, "fs_b:team:call")
	require.NoError(t, err)
	_, err = checkpoints.Load(ctx, "fs_b-turn")
	require.NoError(t, err)
	_, err = tasks.Load(ctx, "fs_b-task")
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(root, ".agents/data/sessions/fs_b/tmp"))
	require.DirExists(t, filepath.Join(root, ".agents/data/sessions/fs_b/agent-state"))
}
