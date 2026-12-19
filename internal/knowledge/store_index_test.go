package knowledge

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TestRebuildIndexListsTopicsAndEntries pins the two-level index: the root
// index.md navigates topics, and each <topic>/index.md lists that topic's
// entries once even after an in-place overwrite.
func TestRebuildIndexListsTopicsAndEntries(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	ctx := context.Background()

	_, err := store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: "entry-1", Topic: "payments", Kind: "rule", Title: "Payment Rule", Summary: "when paying", Content: "first", Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	_, err = store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: "entry-1", Topic: "payments", Kind: "rule", Title: "Payment Rule", Summary: "when paying", Content: "second", Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	_, err = store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: "entry-2", Topic: "deploy", Kind: "fact", Title: "Deploy Note", Summary: "when deploying", Content: "deploy", Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	require.NoError(t, store.RebuildIndex(ctx))

	rootIndex, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.Contains(t, string(rootIndex), "[payments](payments/index.md)")
	require.Contains(t, string(rootIndex), "[deploy](deploy/index.md)")

	paymentsIndex, err := files.Read(".agents/knowledge/payments/index.md")
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(paymentsIndex), "[Payment Rule]"),
		"a topic index lists the entry once, not once per overwrite:\n%s", paymentsIndex)
	require.Contains(t, string(paymentsIndex), "(entry-1.md)")

	// index.md files are navigation, not entries, wherever they live.
	entries, err := store.Load(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

// TestConcurrentSavesAreSerialised covers the per-instance mutex: stores are
// constructed per call site, so two writers held different locks and could
// interleave on the same tree.
func TestConcurrentSavesAreSerialised(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	ctx := context.Background()

	var wait sync.WaitGroup
	for i := 0; i < 8; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			// A fresh instance per writer, exactly like the production call
			// sites do.
			store := NewMarkdownStore(files, ".agents/knowledge")
			_ = store.Save(ctx, types.KnowledgeEntry{
				ID:      fmt.Sprintf("entry-%d", index),
				Title:   "concurrent",
				Content: "body",
				Scope:   types.Scope{Type: "flow"},
			})
		}(i)
	}
	wait.Wait()

	store := NewMarkdownStore(files, ".agents/knowledge")
	entries, err := store.Load(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 8, "every concurrent save must survive: %+v", entries)
}
