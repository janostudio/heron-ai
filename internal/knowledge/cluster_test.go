package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func writeClusterDefs(t *testing.T, files storage.FileStore, root string, defs ...ClusterDef) {
	t.Helper()
	data, err := json.Marshal(clusterFile{Clusters: defs})
	require.NoError(t, err)
	require.NoError(t, files.Write(clusterFilePath(root), data))
}

func seedClusterEntry(t *testing.T, files storage.FileStore, root, id, topic, kind, title, summary, body string, keys []string) {
	t.Helper()
	store := NewMarkdownStore(files, root)
	_, err := store.UpsertActive(context.Background(), types.KnowledgeEntry{
		ID: id, Topic: topic, Kind: kind, Title: title, Summary: summary,
		Content: body, Keys: keys, Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
}

// TestFindAggregatesAcrossEntriesOfOneCluster covers the core change: a query
// is matched per cluster, not per entry, so tokens split across two entries of
// one topic still reach that topic.
func TestFindAggregatesAcrossEntriesOfOneCluster(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	seedClusterEntry(t, files, root, "fact-idem", "payments", "fact",
		"Idempotency key", "retry safety", "use one key per retry", []string{"idempotency"})
	seedClusterEntry(t, files, root, "fact-webhook", "payments", "fact",
		"Webhook signature", "verify callers", "verify the payment provider signature", nil)
	seedClusterEntry(t, files, root, "fact-cron", "cron-schedule", "fact",
		"Cron syntax", "schedule jobs", "the scheduler accepts an interval", nil)
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	result, err := service.Find(ctx, ListRequest{Query: "payment idempotency"})
	require.NoError(t, err)
	require.NotEmpty(t, result.Clusters)
	require.Equal(t, "payments", result.Clusters[0].Topic)
	require.Equal(t, 2, result.Clusters[0].Matched)
	require.Equal(t, 2, result.Clusters[0].Total)
	require.LessOrEqual(t, len(result.Clusters[0].Entries), findEntriesPerHit)
	require.Equal(t, "fact-idem", result.Clusters[0].Entries[0].ID)
}

// TestFindMatchesChineseQuestionAndAliasOnlyCluster pins two paths a reader
// relies on: a Chinese question matches through character bigrams, and a
// cluster whose recorded phrasing matches is returned even when no entry body
// repeats the user's wording.
func TestFindMatchesChineseQuestionAndAliasOnlyCluster(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	seedClusterEntry(t, files, root, "fact-nightly", "nightly-job", "fact",
		"Daily loop entry", "how the nightly run starts", "records the run bookkeeping", nil)
	seedClusterEntry(t, files, root, "fact-logs", "log-layout", "fact",
		"Log layout", "where logs live", "events are appended per day", nil)
	writeClusterDefs(t, files, root, ClusterDef{
		Topic:    "nightly-job",
		Question: "怎么手动重建一次索引",
		Aliases:  []string{"重建一次索引"},
		Covers:   []string{"有没有立即重建的接口"},
	})
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	// Alias-only match: the entries never mention 触发 or RSI, but the
	// cluster's recorded phrasing does.
	result, err := service.Find(ctx, ListRequest{Query: "重建一次索引"})
	require.NoError(t, err)
	require.NotEmpty(t, result.Clusters)
	top := result.Clusters[0]
	require.Equal(t, "nightly-job", top.Topic)
	require.Equal(t, "怎么手动重建一次索引", top.Question)
	require.Equal(t, []string{"重建一次索引"}, top.Aliases)
	require.Equal(t, 0, top.Matched)
	require.Equal(t, 1, top.Total)
}

// TestFindReturnsEmptyWhenNothingMatches keeps the "no knowledge here" answer
// distinguishable from a failed call.
func TestFindReturnsEmptyWhenNothingMatches(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	seedClusterEntry(t, files, root, "fact-cron", "cron-schedule", "fact",
		"Cron syntax", "schedule jobs", "the scheduler accepts an interval", nil)
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	result, err := service.Find(ctx, ListRequest{Query: "kubernetes ingress"})
	require.NoError(t, err)
	require.Empty(t, result.Clusters)
	require.Equal(t, 0, result.TotalClusters)

	_, err = service.Find(ctx, ListRequest{Query: "   "})
	require.Error(t, err)
}

// TestReadTopicReturnsClusterPage covers Knowledge(read, id="<topic>"): the
// cluster page carries the definition header and the entry list, and a missing
// topic still reports ErrPageNotFound for entry reads.
func TestReadTopicReturnsClusterPage(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	seedClusterEntry(t, files, root, "fact-rsi", "how-to-trigger-rsi", "fact",
		"Daily loop entry", "how the nightly run starts", "records the run bookkeeping", nil)
	writeClusterDefs(t, files, root, ClusterDef{
		Topic:    "how-to-trigger-rsi",
		Question: "怎么手动重建一次索引",
		Aliases:  []string{"重建一次索引"},
		Covers:   []string{"有没有立即重建的接口"},
	})
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	page, err := service.ReadPage(ctx, "how-to-trigger-rsi")
	require.NoError(t, err)
	require.Equal(t, "how-to-trigger-rsi", page.Entry.Topic)
	require.Contains(t, page.Body, "怎么手动重建一次索引")
	require.Contains(t, page.Body, "重建一次索引")
	require.Contains(t, page.Body, "有没有立即重建的接口")
	require.Contains(t, page.Body, "Daily loop entry")

	// Entry ids still resolve.
	entry, err := service.ReadPage(ctx, "fact-rsi")
	require.NoError(t, err)
	require.Equal(t, "fact-rsi", entry.Entry.ID)
	require.Contains(t, entry.Body, "run bookkeeping")

	_, err = service.ReadPage(ctx, "no-such-topic")
	require.Error(t, err)
}

// TestRebuildIndexCleansGeneratedClusterPages pins the cleanup marker: a
// generated topic page whose topic lost its entries is removed, while a page
// a person wrote in the same place is kept.
func TestRebuildIndexCleansGeneratedClusterPages(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	require.NoError(t, files.Write(".agents/knowledge/stale/index.md",
		[]byte("<!-- generated-topic-index: stale -->\n# stale\n")))
	require.NoError(t, files.Write(".agents/knowledge/handwritten/index.md",
		[]byte("# My own notes\n")))
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))

	require.False(t, files.Exists(".agents/knowledge/stale/index.md"))
	require.True(t, files.Exists(".agents/knowledge/handwritten/index.md"))
}

// TestKnownTopicsPrefersLargeTopics pins the ordering fix: capping an
// alphabetical list hides the largest topics (and the near-synonyms split off
// from them), so knownTopics orders by entry count first.
func TestKnownTopicsPrefersLargeTopics(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	for i := 0; i < maxKnownTopics+5; i++ {
		id := fmt.Sprintf("fact-aaa-%d", i)
		seedClusterEntry(t, files, root, id, fmt.Sprintf("aaa-%d", i), "fact", fmt.Sprintf("T%d", i), "s", "body", nil)
	}
	seedClusterEntry(t, files, root, "fact-big-1", "zzz-big", "fact", "Big One", "s", "body", nil)
	seedClusterEntry(t, files, root, "fact-big-2", "zzz-big", "fact", "Big Two", "s", "body", nil)
	service := NewDigestService(DigestOptions{Files: files})

	topics := service.knownTopics(ctx, []string{root})
	require.Len(t, topics, maxKnownTopics)
	require.Equal(t, "zzz-big", topics[0], "the largest topic must survive the cap")
}

// TestStrictDuplicateMatchesSimilarTitle covers dedupe beyond key overlap:
// same topic and kind with a near-identical title reuses the existing entry
// even when keys differ or are absent.
func TestStrictDuplicateMatchesSimilarTitle(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	_, err := store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: "fact-trigger-rsi", SchemaVersion: KnowledgeSchemaVersion, Topic: "how-to-trigger-rsi", Kind: "fact",
		Title: "如何手动重建一次索引", Summary: "s", Content: "body",
		Keys: []string{"trigger"}, Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)

	dup, err := strictDuplicate(ctx, store, types.KnowledgeEntry{
		ID: "fact-other", SchemaVersion: KnowledgeSchemaVersion, Topic: "how-to-trigger-rsi", Kind: "fact",
		Title: "如何手动重建一次索引的步骤", Summary: "s", Content: "body",
		Keys: []string{"different"}, Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	require.NotNil(t, dup)
	require.Equal(t, "fact-trigger-rsi", dup.ID)

	noDup, err := strictDuplicate(ctx, store, types.KnowledgeEntry{
		ID: "fact-unrelated", SchemaVersion: KnowledgeSchemaVersion, Topic: "how-to-trigger-rsi", Kind: "fact",
		Title: "日志文件每天轮转", Summary: "s", Content: "body",
		Keys: []string{"logs"}, Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	require.Nil(t, noDup)
}


// TestFindToleratesMalformedClusterDefs keeps search working when the
// optional cluster file is broken: definitions only enrich ranking.
func TestFindToleratesMalformedClusterDefs(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	seedClusterEntry(t, files, root, "fact-cron", "cron-schedule", "fact",
		"Cron syntax", "schedule jobs", "the scheduler accepts an interval", []string{"cron"})
	require.NoError(t, files.Write(clusterFilePath(root), []byte("{not json")))
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	result, err := service.Find(ctx, ListRequest{Query: "cron interval"})
	require.NoError(t, err)
	require.NotEmpty(t, result.Clusters)
	require.Equal(t, "cron-schedule", result.Clusters[0].Topic)
}

// TestFindCoversMatchAndLimit covers two answers the reviewer asked for:
// covered sub-questions count as cluster phrasing, and the cluster limit
// truncates with the flag set.
func TestFindCoversMatchAndLimit(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	for i := 0; i < 3; i++ {
		seedClusterEntry(t, files, root, fmt.Sprintf("fact-cron-%d", i), "cron-schedule", "fact",
			fmt.Sprintf("Cron note %d", i), "schedule jobs", "the scheduler accepts an interval", nil)
	}
	seedClusterEntry(t, files, root, "fact-deploy", "release-flow", "fact",
		"Release steps", "how releases run", "manual checklist lives here", nil)
	writeClusterDefs(t, files, root, ClusterDef{
		Topic:    "release-flow",
		Question: "how does a release run",
		Covers:   []string{"蓝绿发布怎么做"},
	})
	require.NoError(t, NewMarkdownStore(files, root).RebuildIndex(ctx))
	service := NewDigestService(DigestOptions{Files: files})

	// The covered sub-question matches even though no entry repeats it.
	covers, err := service.Find(ctx, ListRequest{Query: "蓝绿发布"})
	require.NoError(t, err)
	require.NotEmpty(t, covers.Clusters)
	require.Equal(t, "release-flow", covers.Clusters[0].Topic)
	require.Equal(t, 0, covers.Clusters[0].Matched)

	// Two clusters match "release cron": hitting both and cutting at one must
	// report truncation.
	both, err := service.Find(ctx, ListRequest{Query: "release cron schedule"})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(both.Clusters), 2)
	require.False(t, both.Truncated)
	limited, err := service.Find(ctx, ListRequest{Query: "release cron schedule", Limit: 1})
	require.NoError(t, err)
	require.Len(t, limited.Clusters, 1)
	require.True(t, limited.Truncated)
}

// TestStrictDuplicateKeepsDistinctShortTitles pins the containment guard: a
// short shared prefix is not the same subject.
func TestStrictDuplicateKeepsDistinctShortTitles(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	_, err := store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: "fact-auth", SchemaVersion: KnowledgeSchemaVersion, Topic: "auth", Kind: "fact",
		Title: "Auth", Summary: "s", Content: "body", Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)

	dup, err := strictDuplicate(ctx, store, types.KnowledgeEntry{
		ID: "fact-auth-flow", SchemaVersion: KnowledgeSchemaVersion, Topic: "auth", Kind: "fact",
		Title: "Auth flow", Summary: "s", Content: "body", Scope: types.Scope{Type: "flow"},
	})
	require.NoError(t, err)
	require.Nil(t, dup, "a shared prefix must not merge two distinct subjects")
}
