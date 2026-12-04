package state

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestAddListGetUpdateRemove(t *testing.T) {
	store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
	ctx := context.Background()

	require.NoError(t, store.Add(ctx, "agent-a", FieldConfirmed, "first todo", "", "agent-a(e-1)"))
	require.NoError(t, store.Add(ctx, "agent-a", FieldConfirmed, "second todo", "", "agent-a(e-2)"))

	items, err := store.List(ctx, "agent-a", FieldConfirmed)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "first todo", items[0].Text)
	assert.NotEmpty(t, items[0].ID)
	assert.NotEqual(t, items[0].ID, items[1].ID)
	assert.Equal(t, "agent-a(e-1)", items[0].AddedBy)
	assert.Equal(t, "agent-a(e-2)", items[1].AddedBy)

	got, err := store.Get(ctx, "agent-a", FieldConfirmed, items[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "first todo", got.Text)

	require.NoError(t, store.Update(ctx, "agent-a", FieldConfirmed, items[0].ID, "updated todo", "", "agent-a(e-3)"))
	got, err = store.Get(ctx, "agent-a", FieldConfirmed, items[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "updated todo", got.Text)
	assert.Equal(t, "agent-a(e-3)", got.HandledBy)
	assert.Equal(t, "agent-a(e-1)", got.AddedBy, "AddedBy must survive an update")

	require.NoError(t, store.Remove(ctx, "agent-a", FieldConfirmed, items[0].ID))
	items, err = store.List(ctx, "agent-a", FieldConfirmed)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "second todo", items[0].Text)
}

func TestSetClearGoal(t *testing.T) {
	store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
	ctx := context.Background()

	require.NoError(t, store.SetGoal(ctx, "agent-a", "ship the feature"))
	snapshot, err := store.LoadAgentState(ctx, "agent-a")
	require.NoError(t, err)
	assert.Equal(t, "ship the feature", snapshot.Goal)

	require.NoError(t, store.ClearGoal(ctx, "agent-a"))
	snapshot, err = store.LoadAgentState(ctx, "agent-a")
	require.NoError(t, err)
	assert.Empty(t, snapshot.Goal)
}

func TestCRUDRejectsUnsupportedField(t *testing.T) {
	store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
	ctx := context.Background()

	err := store.Add(ctx, "agent-a", StateField("bogus"), "x", "", "")
	require.Error(t, err)

	err = store.Add(ctx, "agent-a", FieldGoal, "x", "", "")
	require.Error(t, err)

	err = store.Add(ctx, "agent-a", FieldWorkspace, "x", "", "")
	require.Error(t, err)
}

func TestRemoveMissingReturnsError(t *testing.T) {
	store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
	ctx := context.Background()

	err := store.Remove(ctx, "agent-a", FieldConfirmed, "does-not-exist")
	require.Error(t, err)
}

func TestRecordIDsAddRemoveList(t *testing.T) {
	store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
	ctx := context.Background()

	require.NoError(t, store.Add(ctx, "agent-a", FieldRecordIDs, "rec-1", "", ""))
	require.NoError(t, store.Add(ctx, "agent-a", FieldRecordIDs, "rec-2", "", ""))

	items, err := store.List(ctx, "agent-a", FieldRecordIDs)
	require.NoError(t, err)
	require.Len(t, items, 2)

	require.NoError(t, store.Remove(ctx, "agent-a", FieldRecordIDs, "rec-1"))
	items, err = store.List(ctx, "agent-a", FieldRecordIDs)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "rec-2", items[0].ID)
}

// TestConcurrentAddKeepsOneInProgress guards the invariant that racing writers
// never leave two entries in progress on one block.
//
// The window it describes is narrow and this test does not reproduce it
// reliably: withBlockLock fails fast, so a loser usually reports a busy block
// instead of reaching the write. The invariant is kept as a guard, not as
// proof — the reason the check and the write share one lock is that a check
// outside it can pass for two writers before either saves.
func TestConcurrentAddKeepsOneInProgress(t *testing.T) {
	const (
		rounds  = 20
		writers = 8
	)
	for round := 0; round < rounds; round++ {
		store := NewStore(storage.NewFileStore(t.TempDir()), Limits{})
		ctx := context.Background()
		agentID := fmt.Sprintf("agent-%d", round)

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < writers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// Losers fail either on the in_progress rule or on a busy
				// block. Both are correct, so the error is not the assertion.
				_ = store.Add(ctx, agentID, FieldNextSteps, "task", types.StateStatusInProgress, agentID)
			}()
		}
		close(start)
		wg.Wait()

		items, err := store.List(ctx, agentID, FieldNextSteps)
		require.NoError(t, err)
		inProgress := 0
		for _, item := range items {
			if item.Status == types.StateStatusInProgress {
				inProgress++
			}
		}
		require.LessOrEqual(t, inProgress, 1, "round %d left %d entries in progress", round, inProgress)
	}
}
