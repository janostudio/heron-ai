package knowledge

import (
	"context"
	"strings"
	"testing"

	"github.com/adrg/frontmatter"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// badOldKnowledgeFile is a file written by the model with an unquoted title
// containing ": ", which the strict parser rejects and normalizeModelFrontmatter
// repairs.
const badOldKnowledgeFile = "---\nid: fact-old-bad\nkind: fact\ntopic: general\ntitle: 旧文件标题: 带冒号\nsummary: 旧文件摘要\nscope:\n  type: flow\nconfidence: high\n---\n\nBody of the old file.\n"

func TestMarkdownStoreLoadReadsLegacyBadFrontmatter(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	require.NoError(t, files.Write(".agents/knowledge/general/fact-old-bad.md", []byte(badOldKnowledgeFile)))

	var probe types.KnowledgeEntry
	_, strictErr := frontmatter.Parse(strings.NewReader(badOldKnowledgeFile), &probe)
	require.Error(t, strictErr, "the fixture must fail the strict parser, otherwise the test proves nothing")

	entries, err := store.Load(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "fact", entries[0].Kind)
	require.Equal(t, "general", entries[0].Topic)
	require.Contains(t, entries[0].Title, "旧文件标题")
	require.Equal(t, "旧文件摘要", entries[0].Summary)
}

func TestMarkdownStoreLoadKeepsValidEntriesUnchanged(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	valid := "---\nid: fact-valid\nkind: fact\ntopic: general\ntitle: Valid Entry\nsummary: valid summary\nscope:\n  type: flow\nconfidence: high\n---\n\nValid body.\n"
	require.NoError(t, files.Write(".agents/knowledge/general/fact-valid.md", []byte(valid)))

	entries, err := store.Load(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "fact-valid", entries[0].ID)
	require.Equal(t, "Valid Entry", entries[0].Title)
	require.Equal(t, "general", entries[0].Topic)
	require.Equal(t, "fact", entries[0].Kind)
	require.Equal(t, "valid summary", entries[0].Summary)
}

func TestMarkdownStoreLoadStillRejectsUnfixableFrontmatter(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	broken := "---\nid: fact-broken\nkind: fact\ntopic: general\ntitle: [unclosed\nsummary: s\nscope:\n  type: flow\nconfidence: high\n---\n\nBody.\n"
	require.NoError(t, files.Write(".agents/knowledge/general/fact-broken.md", []byte(broken)))
	require.Equal(t, broken, normalizeModelFrontmatter(broken), "the fixture must stay broken after normalization")

	_, err := store.Load(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "parse knowledge")
}

func TestParseIndexedPageReadsLegacyBadFrontmatter(t *testing.T) {
	page, err := parseIndexedPage(".agents/knowledge", ".agents/knowledge/general/fact-old-bad.md", []byte(badOldKnowledgeFile))
	require.NoError(t, err)
	require.Equal(t, "fact", page.entry.Kind)
	require.Equal(t, "general", page.entry.Topic)
	require.Contains(t, page.entry.Title, "旧文件标题")
}
