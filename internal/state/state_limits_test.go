package state

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestForConfigAppliesBlockBudget(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{})
	ctx := context.Background()
	configured := store.ForConfig(types.StateConfig{MaxChars: 12000, MaxItems: 20})

	entry := strings.Repeat("长内容", 80)
	for i := 0; i < 15; i++ {
		_, err := configured.AddEntry(ctx, "worker", FieldNextSteps, entry, "", "")
		require.NoError(t, err)
	}
	data, err := files.Read(".agents/data/sessions/_nosession/agent-state/default/worker/next_steps.md")
	require.NoError(t, err)
	require.Greater(t, len(data), 4000, "the configured max_chars must be the limit that applies")
}

func TestBlockWriteRejectsOverBudgetWithoutTrimming(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{}).ForConfig(types.StateConfig{MaxChars: 500})
	ctx := context.Background()

	_, err := store.AddEntry(ctx, "worker", FieldDecisions, strings.Repeat("x", 200), "", "")
	require.NoError(t, err)
	before, err := files.Read(".agents/data/sessions/_nosession/agent-state/default/worker/decisions.md")
	require.NoError(t, err)

	_, err = store.AddEntry(ctx, "worker", FieldDecisions, strings.Repeat("y", 200), "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "would exceed max_chars=500")
	after, readErr := files.Read(".agents/data/sessions/_nosession/agent-state/default/worker/decisions.md")
	require.NoError(t, readErr)
	assert.Equal(t, string(before), string(after), "a rejected write must leave the block untouched")
}

func TestAddEntryEvictsCompletedAtMaxItems(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{MaxItems: 2})
	ctx := context.Background()

	first, err := store.AddEntry(ctx, "worker", FieldNextSteps, "one", "", "")
	require.NoError(t, err)
	second, err := store.AddEntry(ctx, "worker", FieldNextSteps, "two", "", "")
	require.NoError(t, err)

	_, err = store.AddEntry(ctx, "worker", FieldNextSteps, "three", "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is full (max_items=2)")

	require.NoError(t, store.Update(ctx, "worker", FieldNextSteps, first.ID, "", types.StateStatusCompleted, "worker"))
	third, err := store.AddEntry(ctx, "worker", FieldNextSteps, "three", "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{first.ID}, third.Evicted)
	assert.Equal(t, 2, third.Entries)

	items, err := store.List(ctx, "worker", FieldNextSteps)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, []string{second.ID, third.ID}, []string{items[0].ID, items[1].ID})
}

func TestEntryTextLimitsRejectLongEntries(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{})
	ctx := context.Background()

	_, err := store.AddEntry(ctx, "worker", FieldNextSteps, strings.Repeat("步", 301), "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit is 300")

	_, err = store.AddEntry(ctx, "worker", FieldDecisions, strings.Repeat("d", 501), "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit is 500")

	require.Error(t, store.SetGoal(ctx, "worker", strings.Repeat("g", 1001)))

	added, err := store.AddEntry(ctx, "worker", FieldDecisions, "short", "", "")
	require.NoError(t, err)
	require.Error(t, store.Update(ctx, "worker", FieldDecisions, added.ID, strings.Repeat("d", 501), "", ""))
}

func TestItemIDIsUniqueAcrossRestarts(t *testing.T) {
	seen := make(map[string]bool, 500)
	for i := 0; i < 500; i++ {
		id := newItemID()
		require.True(t, strings.HasPrefix(id, "i-"))
		require.False(t, seen[id], "duplicate id %q", id)
		seen[id] = true
	}
	assert.False(t, seen["i-1"], "ids must not restart at the process-local counter value")
}

func TestDuplicateItemIDsAreAmbiguous(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{})
	ctx := context.Background()

	block := types.StateBlock{
		Name: types.StateBlockNextSteps, Revision: 1, UpdatedAt: time.Now().UTC(),
		Items: []types.StateItem{
			{ID: "i-1", Text: "one", Status: types.StateStatusPending},
			{ID: "i-1", Text: "two", Status: types.StateStatusPending},
		},
	}
	data, err := encodeBlock(block)
	require.NoError(t, err)
	require.NoError(t, files.Write(store.blockPath("worker", types.StateBlockNextSteps), data))

	err = store.Update(ctx, "worker", FieldNextSteps, "i-1", "rewritten", "", "worker")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous")
	require.Error(t, store.Remove(ctx, "worker", FieldNextSteps, "i-1"))
	_, err = store.Get(ctx, "worker", FieldNextSteps, "i-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous")
}

func TestUpdateGoalAndClearBlocks(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewStore(files, Limits{})
	ctx := context.Background()

	require.NoError(t, store.Update(ctx, "worker", FieldGoal, "", "new goal", "", "worker"))
	goal, err := store.LoadBlock(ctx, "worker", types.StateBlockGoal)
	require.NoError(t, err)
	assert.Equal(t, "new goal", goal.Goal)

	removed, err := store.Clear(ctx, "worker", FieldGoal, "")
	require.NoError(t, err)
	assert.Equal(t, 1, removed)

	pending, err := store.AddEntry(ctx, "worker", FieldNextSteps, "pending", "", "")
	require.NoError(t, err)
	done, err := store.AddEntry(ctx, "worker", FieldNextSteps, "done", types.StateStatusCompleted, "")
	require.NoError(t, err)
	removed, err = store.Clear(ctx, "worker", FieldNextSteps, types.StateStatusCompleted)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	items, err := store.List(ctx, "worker", FieldNextSteps)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, pending.ID, items[0].ID)
	assert.NotEqual(t, done.ID, items[0].ID)

	removed, err = store.Clear(ctx, "worker", FieldNextSteps, "")
	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	items, err = store.List(ctx, "worker", FieldNextSteps)
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestInstanceScopeIsolationAndPaths(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	base := NewStore(files, Limits{})
	ctx := context.Background()

	shared, err := base.ForInstance("fs-a", "fs-a:team")
	require.NoError(t, err)
	otherSession, err := base.ForInstance("fs-b", "fs-b:team")
	require.NoError(t, err)
	isolated1, err := base.ForInstance("fs-a", "fs-a:analyze:1")
	require.NoError(t, err)
	isolated2, err := base.ForInstance("fs-a", "fs-a:analyze:2")
	require.NoError(t, err)

	require.NoError(t, shared.SetGoal(ctx, "worker", "task a"))
	require.NoError(t, shared.Add(ctx, "worker", FieldDecisions, "shared-a", "", ""))
	require.NoError(t, otherSession.Add(ctx, "worker", FieldDecisions, "shared-b", "", ""))
	require.NoError(t, isolated1.Add(ctx, "worker", FieldDecisions, "iso-1", "", ""))
	require.NoError(t, isolated2.Add(ctx, "worker", FieldDecisions, "iso-2", "", ""))

	sharedItems, err := shared.List(ctx, "worker", FieldDecisions)
	require.NoError(t, err)
	require.Len(t, sharedItems, 1)
	assert.Equal(t, "shared-a", sharedItems[0].Text)

	sessionItems, err := otherSession.List(ctx, "worker", FieldDecisions)
	require.NoError(t, err)
	require.Len(t, sessionItems, 1)
	assert.Equal(t, "shared-b", sessionItems[0].Text)

	isoItems, err := isolated1.List(ctx, "worker", FieldDecisions)
	require.NoError(t, err)
	require.Len(t, isoItems, 1)
	assert.Equal(t, "iso-1", isoItems[0].Text)

	otherIso, err := isolated2.List(ctx, "worker", FieldDecisions)
	require.NoError(t, err)
	require.Len(t, otherIso, 1)
	assert.Equal(t, "iso-2", otherIso[0].Text)

	assert.True(t, files.Exists(".agents/data/sessions/fs-a/agent-state/team/worker/decisions.md"))
	assert.True(t, files.Exists(".agents/data/sessions/fs-b/agent-state/team/worker/decisions.md"))
	assert.True(t, files.Exists(".agents/data/sessions/fs-a/agent-state/analyze:1/worker/decisions.md"))
	assert.True(t, files.Exists(".agents/data/sessions/fs-a/agent-state/analyze:2/worker/decisions.md"))
	assert.False(t, files.Exists(".agents/data/agents/worker/state/goal.md"))

	noSession, err := base.ForInstance("", "")
	require.NoError(t, err)
	require.NoError(t, noSession.Add(ctx, "worker", FieldConfirmed, "loose", "", ""))
	assert.True(t, files.Exists(".agents/data/sessions/_nosession/agent-state/default/worker/confirmed.md"))

	_, err = base.ForInstance("../escape", "x")
	require.Error(t, err)
	_, err = base.ForInstance("fs-a", "bad/instance")
	require.Error(t, err)
	assert.NotEqual(t, shared.lockKey("worker", types.StateBlockNextSteps), isolated1.lockKey("worker", types.StateBlockNextSteps))
	assert.NotEqual(t, isolated1.lockKey("worker", types.StateBlockNextSteps), isolated2.lockKey("worker", types.StateBlockNextSteps))
}
