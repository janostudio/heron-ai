package agent

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A second process sharing the workspace must not fail a running task whose
// owner is still alive: that falsely reports a restart and triggers retries.
func TestRecoverLeavesTaskOfLiveOwnerRunning(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	host, _ := os.Hostname()
	now := time.Now().UTC()
	require.NoError(t, store.Save(context.Background(), types.ToolTask{
		ID:          "task-live",
		ToolName:    "TeamRun",
		Status:      types.ToolTaskRunning,
		RestartSafe: false,
		OwnerPID:    os.Getpid(),
		OwnerHost:   host,
		CreatedAt:   now,
		UpdatedAt:   now,
	}))
	async := NewAsyncToolExecutor(store, &recordingToolExecutor{})

	require.NoError(t, async.Recover(context.Background()))

	task, err := store.Load(context.Background(), "task-live")
	require.NoError(t, err)
	require.Equal(t, types.ToolTaskRunning, task.Status)
	require.Empty(t, task.Error)
}

func TestRecoverFailsTaskOfDeadOwner(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	host, _ := os.Hostname()
	now := time.Now().UTC()
	require.NoError(t, store.Save(context.Background(), types.ToolTask{
		ID:          "task-dead",
		ToolName:    "TeamRun",
		Status:      types.ToolTaskRunning,
		RestartSafe: false,
		OwnerPID:    1 << 30,
		OwnerHost:   host,
		CreatedAt:   now,
		UpdatedAt:   now,
	}))
	async := NewAsyncToolExecutor(store, &recordingToolExecutor{})

	require.NoError(t, async.Recover(context.Background()))

	task, err := store.Load(context.Background(), "task-dead")
	require.NoError(t, err)
	require.Equal(t, types.ToolTaskFailed, task.Status)
	require.Equal(t, InterruptedByRestartError, task.Error)
}

func TestRecoverDoesNotStartQueuedTaskOfLiveOwner(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	host, _ := os.Hostname()
	now := time.Now().UTC()
	require.NoError(t, store.Save(context.Background(), types.ToolTask{
		ID:          "task-queued-live",
		ToolName:    "TeamRun",
		Status:      types.ToolTaskQueued,
		RestartSafe: true,
		OwnerPID:    os.Getpid(),
		OwnerHost:   host,
		CreatedAt:   now,
		UpdatedAt:   now,
	}))
	executor := &recordingToolExecutor{}
	async := NewAsyncToolExecutor(store, executor)

	require.NoError(t, async.Recover(context.Background()))

	task, err := store.Load(context.Background(), "task-queued-live")
	require.NoError(t, err)
	require.Equal(t, types.ToolTaskQueued, task.Status)
	require.Empty(t, executor.names)
}
