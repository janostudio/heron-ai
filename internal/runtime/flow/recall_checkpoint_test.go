package flow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// recallCheckpointStore records what deleteRecalledCheckpoints asks of the
// checkpoint store, so the cleanup can be checked for both its deletes and the
// absence of a directory-wide List.
type recallCheckpointStore struct {
	items   map[string]types.AgentCheckpoint
	lists   int
	deleted []string
}

func (s *recallCheckpointStore) Save(_ context.Context, checkpoint types.AgentCheckpoint) error {
	if s.items == nil {
		s.items = map[string]types.AgentCheckpoint{}
	}
	s.items[checkpoint.ID] = checkpoint
	return nil
}

func (s *recallCheckpointStore) Load(_ context.Context, id string) (*types.AgentCheckpoint, error) {
	checkpoint, ok := s.items[id]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return &checkpoint, nil
}

func (s *recallCheckpointStore) List(_ context.Context) ([]types.AgentCheckpoint, error) {
	s.lists++
	return nil, errors.New("recall must not list checkpoints")
}

func (s *recallCheckpointStore) Delete(_ context.Context, id string) error {
	s.deleted = append(s.deleted, id)
	delete(s.items, id)
	return nil
}

// A recall drops the checkpoints of the recalled call turns by id. Listing the
// directory made the cost of one recall grow with the number of checkpoints
// stored, none of which the recalled turn owns.
func TestDeleteRecalledCheckpointsDeletesByIdWithoutListing(t *testing.T) {
	store := &recallCheckpointStore{items: map[string]types.AgentCheckpoint{
		"tt-1:work":   {ID: "tt-1:work", TeamTurnID: "tt-1", CallID: "work", AgentTurnID: "tt-1:work"},
		"tt-2:review": {ID: "tt-2:review", TeamTurnID: "tt-2", CallID: "review", AgentTurnID: "tt-2:review"},
	}}
	runtime := NewRuntime(nil, nil, nil, nil)
	runtime.SetCheckpointStore(store)

	require.NoError(t, runtime.deleteRecalledCheckpoints(context.Background(), []string{"tt-1:work"}))

	assert.Equal(t, 0, store.lists)
	assert.Equal(t, []string{"tt-1:work"}, store.deleted)
	_, kept := store.items["tt-2:review"]
	assert.True(t, kept, "a checkpoint outside the recalled turns must stay")
}

// The cleanup runs again on a retried recall, so a checkpoint that is already
// gone is not an error.
func TestDeleteRecalledCheckpointsIsIdempotent(t *testing.T) {
	store := &recallCheckpointStore{}
	runtime := NewRuntime(nil, nil, nil, nil)
	runtime.SetCheckpointStore(store)

	require.NoError(t, runtime.deleteRecalledCheckpoints(context.Background(), []string{"tt-gone:work"}))
}
