package knowledge

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func wikiPage(id, topic, kind, title, summary string, tags []string, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "id: %s\nkind: %s\ntopic: %s\ntitle: %s\nsummary: %s\nstatus: active\n", id, kind, topic, title, summary)
	b.WriteString("scope:\n  type: flow\n")
	if len(tags) > 0 {
		fmt.Fprintf(&b, "tags: [%s]\n", strings.Join(tags, ", "))
	}
	b.WriteString("---\n\n")
	b.WriteString(body)
	b.WriteString("\n")
	return b.String()
}

func TestReadPageExpandsTransclusionsAndReportsLinks(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/overview.md", wikiPage(
		"overview", "guide", "fact", "Overview", "guide overview", []string{"docs"},
		"# Overview\n\nSee [[alpha]] and [[guide/alpha|Alpha]].\n\n![[alpha]]\n\n![[detail#Rules]]\n\n![[missing]]\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/guide/alpha.md", wikiPage(
		"alpha", "guide", "rule", "Alpha", "alpha page", []string{"docs"},
		"# Alpha\n\nalpha body with [[overview]]\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/ref/detail.md", wikiPage(
		"detail", "ref", "fact", "Detail", "detail page", nil,
		"# Detail\n\n## Rules\n- rule one\n\n## Other\n- not included\n"))

	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	read, err := service.ReadPage(ctx, "overview")
	require.NoError(t, err)
	require.Equal(t, "overview", read.Entry.ID)
	require.Equal(t, "guide", read.Entry.Topic)
	require.Equal(t, []string{"docs"}, read.Entry.Tags)
	require.Contains(t, read.Body, "alpha body with [[overview]]", "the full embed must be expanded")
	require.Contains(t, read.Body, "- rule one", "the anchored section must be expanded")
	require.NotContains(t, read.Body, "- not included", "content after the section must not leak in")
	require.Contains(t, read.Body, "> [missing transclusion: missing]")

	var missing, alphaEmbed *PageLink
	for i := range read.Links {
		link := &read.Links[i]
		switch {
		case link.Target == "missing":
			missing = link
		case link.Target == "alpha" && link.Relation == "embed":
			alphaEmbed = link
		}
	}
	require.NotNil(t, missing)
	require.False(t, missing.Resolved)
	require.NotNil(t, alphaEmbed)
	require.True(t, alphaEmbed.Resolved)
	require.Equal(t, ".agents/knowledge/guide/alpha.md", alphaEmbed.Path)

	links, err := service.Links(ctx, "alpha")
	require.NoError(t, err)
	require.NotEmpty(t, links.Backlinks)
	foundOverview := false
	for _, backlink := range links.Backlinks {
		if backlink.SourceID == "overview" {
			foundOverview = true
		}
	}
	require.True(t, foundOverview, "alpha must have overview as a backlink: %+v", links.Backlinks)
}

func TestReadPageStopsTransclusionCycles(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/cycle-a.md", wikiPage(
		"cycle-a", "guide", "fact", "Cycle A", "a", nil, "# Cycle A\n\n![[cycle-b]]\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/guide/cycle-b.md", wikiPage(
		"cycle-b", "guide", "fact", "Cycle B", "b", nil, "# Cycle B\n\n![[cycle-a]]\n"))
	service := NewDigestService(DigestOptions{Files: files})

	read, err := service.ReadPage(context.Background(), "cycle-a")
	require.NoError(t, err)
	require.Contains(t, read.Body, "transclusion cycle")
}

func TestLinksGraphTagsAndVisibility(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/a.md", wikiPage(
		"a", "guide", "fact", "Page A", "a", []string{"shared"}, "# A\n\nSee [[b]].\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/guide/b.md", wikiPage(
		"b", "guide", "fact", "Page B", "b", []string{"shared"}, "# B\n\nSee [[a]].\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/other/c.md", wikiPage(
		"c", "other", "fact", "Page C", "c", []string{"other"}, "# C\n\nSee [[a]] and [[secret]].\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/guide/secret.md", wikiPage(
		"secret", "guide", "fact", "Secret", "private", []string{"shared"}, "# Secret\n\nSee [[a]].\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	links, err := service.Links(ctx, "a")
	require.NoError(t, err)
	require.NotEmpty(t, links.Links)
	backlinkSources := map[string]bool{}
	for _, backlink := range links.Backlinks {
		backlinkSources[backlink.SourceID] = true
	}
	require.True(t, backlinkSources["b"])
	require.True(t, backlinkSources["c"])
	require.True(t, backlinkSources["secret"], "operator view sees private source pages")

	scoped := withTestToolScope(ctx, "agent-x", "team-b")
	scopedLinks, err := service.Links(scoped, "a")
	require.NoError(t, err)
	scopedSources := map[string]bool{}
	for _, backlink := range scopedLinks.Backlinks {
		scopedSources[backlink.SourceID] = true
	}
	require.True(t, scopedSources["b"])
	require.False(t, scopedSources["secret"], "another team's private page must not appear")

	tags, err := service.Tags(ctx)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, tag := range tags.Tags {
		counts[tag.Tag] = tag.Count
	}
	require.Equal(t, 3, counts["shared"])
	require.Equal(t, 1, counts["other"])

	filtered, err := service.List(ctx, ListRequest{Tag: "shared"})
	require.NoError(t, err)
	require.Equal(t, 3, filtered.Total, "both global shared pages plus the private shared page for the operator")

	graph, err := service.Graph(ctx, GraphRequest{})
	require.NoError(t, err)
	require.Equal(t, 4, graph.Total)
	edges := map[string]bool{}
	for _, edge := range graph.Edges {
		edges[edge.From+"->"+edge.To] = true
	}
	require.True(t, edges["a->b"])
	require.True(t, edges["b->a"])
	require.True(t, edges["c->a"])
	require.True(t, edges["secret->a"])

	cRestricted, err := service.Graph(ctx, GraphRequest{Tag: "shared"})
	require.NoError(t, err)
	cRestrictedEdges := map[string]bool{}
	for _, edge := range cRestricted.Edges {
		cRestrictedEdges[edge.From+"->"+edge.To] = true
	}
	require.True(t, cRestrictedEdges["a->b"])
	require.True(t, cRestrictedEdges["b->a"])
	require.False(t, cRestrictedEdges["c->a"], "nodes outside the tag filter are not part of the induced graph")

	scopedGraph, err := service.Graph(scoped, GraphRequest{})
	require.NoError(t, err)
	for _, node := range scopedGraph.Nodes {
		require.NotEqual(t, "secret", node.ID)
	}
}

func withTestToolScope(ctx context.Context, agentID, teamID string) context.Context {
	return types.WithToolScope(ctx, types.ToolScope{AgentID: agentID, TeamID: teamID})
}

func testKnowledgeEntry(id, topic, title string, tags []string) types.KnowledgeEntry {
	return types.KnowledgeEntry{
		ID: id, Kind: "fact", Topic: topic, Title: title, Summary: "summary " + id,
		Content: "body " + id, Tags: tags, Scope: types.Scope{Type: "flow"}, Status: "active",
	}
}

func TestIndexSyncReflectsFileChanges(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/page.md", wikiPage(
		"page", "guide", "fact", "Page", "summary", nil, "# Page\n\nzebra body\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	result, err := service.List(ctx, ListRequest{Query: "zebra"})
	require.NoError(t, err)
	require.Equal(t, 1, result.Total)
	require.True(t, files.Exists(".agents/data/knowledge-index/knowledge.db"))

	// Same path, new content: incremental sync must pick up the new tokens.
	writeRawKnowledge(t, files, ".agents/knowledge/guide/page.md", wikiPage(
		"page", "guide", "fact", "Page", "summary", nil, "# Page\n\ngiraffe body\n"))
	result, err = service.List(ctx, ListRequest{Query: "zebra"})
	require.NoError(t, err)
	require.Equal(t, 0, result.Total)
	result, err = service.List(ctx, ListRequest{Query: "giraffe"})
	require.NoError(t, err)
	require.Equal(t, 1, result.Total)

	require.NoError(t, files.Delete(".agents/knowledge/guide/page.md"))
	result, err = service.List(ctx, ListRequest{Query: "giraffe"})
	require.NoError(t, err)
	require.Equal(t, 0, result.Total)
}

func TestRebuildIndexWritesTagPagesSkippedByLoad(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	ctx := context.Background()
	_, err := store.UpsertActive(ctx, testKnowledgeEntry("a", "guide", "Page A", []string{"shared"}))
	require.NoError(t, err)
	_, err = store.UpsertActive(ctx, testKnowledgeEntry("b", "guide", "Page B", []string{"shared", "other"}))
	require.NoError(t, err)
	require.NoError(t, store.RebuildIndex(ctx))

	tagPage, err := files.Read(".agents/knowledge/.tags/shared.md")
	require.NoError(t, err)
	require.Contains(t, string(tagPage), "[[guide/a|Page A]]")
	rootIndex, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.NotContains(t, string(rootIndex), ".tags/", "tag pages are indexed under .tags/index.md, not the root index")
	tagIndex, err := files.Read(".agents/knowledge/.tags/index.md")
	require.NoError(t, err)
	require.Contains(t, string(tagIndex), "[shared](.tags/shared.md)")

	entries, err := store.Load(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 2, "generated tag pages must not be loaded as entries")
}

func TestReindexRebuildsDerivedDatabase(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/page.md", wikiPage(
		"page", "guide", "fact", "Page", "summary", []string{"shared"}, "# Page\n\nSee [[other]].\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	stats, err := service.Reindex(ctx)
	require.NoError(t, err)
	require.True(t, stats.Rebuilt)
	require.Equal(t, 1, stats.Pages)
	require.NotZero(t, stats.Terms)
	require.Equal(t, 1, stats.Links)
	require.Equal(t, 1, stats.Tags)
}

func TestScopedIndexOperationsPreserveInvisibleTrees(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/global.md", wikiPage(
		"global", "guide", "fact", "Global", "global page", nil, "# Global\n\nglobal body\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/guide/private.md", wikiPage(
		"private", "guide", "fact", "Private", "private page", nil, "# Private\n\nprivate body\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	scoped := withTestToolScope(ctx, "meta", "meta")
	result, err := service.List(scoped, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 1, result.Total, "a scoped caller only sees the global tree")

	// The scoped sync must not delete rows for invisible roots.
	operator, err := service.List(ctx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 2, operator.Total)

	scopedStats, err := service.Reindex(scoped)
	require.NoError(t, err)
	require.Equal(t, 1, scopedStats.Pages, "a scoped reindex only rebuilds visible trees")
	operator, err = service.List(ctx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 2, operator.Total, "invisible rows survive a scoped reindex")
	stats, err := service.Reindex(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, stats.Pages)
}

func TestWikiSyntaxIgnoresCodeBlocksAndInlineCode(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	body := "# Code\n\nInline `[[target]]` and `![[target]]` stay literal.\n\n" +
		"```markdown\n[[target]]\n![[target]]\n```\n\n" +
		"Real link [[target]].\n"
	writeRawKnowledge(t, files, ".agents/knowledge/guide/code.md", wikiPage(
		"code", "guide", "fact", "Code", "code page", nil, body))
	writeRawKnowledge(t, files, ".agents/knowledge/guide/target.md", wikiPage(
		"target", "guide", "fact", "Target", "target", nil, "# Target\n\ntarget body\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	read, err := service.ReadPage(ctx, "code")
	require.NoError(t, err)
	require.Contains(t, read.Body, "```markdown\n[[target]]\n![[target]]\n```")
	require.Len(t, read.Links, 1, "only the real link outside code is reported")
	require.Equal(t, "link", read.Links[0].Relation)
	require.True(t, read.Links[0].Resolved, "real link resolves")

	links, err := service.Links(ctx, "target")
	require.NoError(t, err)
	require.Len(t, links.Backlinks, 1)
	require.Equal(t, "code", links.Backlinks[0].SourceID)
}

func TestBacklinksRespectPerTreeResolution(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/dup.md", wikiPage(
		"dup", "guide", "fact", "Global Dup", "global dup", nil, "# Global Dup\n\nbody\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/guide/dup.md", wikiPage(
		"dup", "guide", "fact", "Team Dup", "team dup", nil, "# Team Dup\n\nbody\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/guide/secret.md",
		"---\nid: secret\nkind: fact\ntopic: guide\ntitle: Secret\nsummary: secret\nstatus: active\nscope:\n  type: team\n  teams: [team-a]\n---\n\n# Secret\n\nSee [[dup]].\n")
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	globalLinks, err := service.Links(ctx, "dup")
	require.NoError(t, err)
	for _, backlink := range globalLinks.Backlinks {
		require.NotEqual(t, "secret", backlink.SourceID,
			"secret's [[dup]] resolves inside team-a, not to the global dup")
	}
	teamLinks, err := service.Links(ctx, ".agents/teams/team-a/knowledge/guide/dup.md")
	require.NoError(t, err)
	require.Len(t, teamLinks.Backlinks, 1)
	require.Equal(t, "secret", teamLinks.Backlinks[0].SourceID)

	graph, err := service.Graph(ctx, GraphRequest{})
	require.NoError(t, err)
	require.Equal(t, 3, len(graph.Nodes))
	require.Equal(t, 3, graph.Total)
	require.NotNil(t, graph.Edges)
	require.Len(t, graph.Edges, 1)
	require.Equal(t, ".agents/teams/team-a/knowledge/guide/secret.md", graph.Edges[0].FromPath)
	require.Equal(t, ".agents/teams/team-a/knowledge/guide/dup.md", graph.Edges[0].ToPath)
	require.Equal(t, ".agents/teams/team-a/knowledge", graph.Edges[0].FromRoot)
	require.Equal(t, ".agents/teams/team-a/knowledge", graph.Edges[0].ToRoot)
	seenPaths := map[string]int{}
	for _, node := range graph.Nodes {
		seenPaths[node.Path]++
	}
	for path, count := range seenPaths {
		require.Equal(t, 1, count, "node path %s must be unique", path)
	}

	// A path spec addresses one of two same-id pages unambiguously.
	readTeam, err := service.ReadPage(ctx, ".agents/teams/team-a/knowledge/guide/dup.md")
	require.NoError(t, err)
	require.Equal(t, "Team Dup", readTeam.Entry.Title)
}

func TestOutgoingLinksReportMissingSectionAndEmptyArrays(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/knowledge/guide/embed.md", wikiPage(
		"embed", "guide", "fact", "Embed", "embed page", nil,
		"# Embed\n\n![[target#Nope]]\n```\n[[ignored]]\n```\n![[target#Real]]\n"))
	writeRawKnowledge(t, files, ".agents/knowledge/guide/target.md", wikiPage(
		"target", "guide", "fact", "Target", "target", nil,
		"# Target\n\n## Real\n\nreal section\n"))
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	links, err := service.Links(ctx, "embed")
	require.NoError(t, err)
	require.Len(t, links.Links, 2)
	byAnchor := map[string]PageLink{}
	for _, link := range links.Links {
		byAnchor[link.Anchor] = link
	}
	require.False(t, byAnchor["Nope"].Resolved, "missing section means the link does not fully resolve")
	require.True(t, byAnchor["Nope"].MissingSection)
	require.True(t, byAnchor["Real"].Resolved)
	require.False(t, byAnchor["Real"].MissingSection)

	targetLinks, err := service.Links(ctx, "target")
	require.NoError(t, err)
	require.Len(t, targetLinks.Backlinks, 2)
	backlinks := map[string]Backlink{}
	for _, backlink := range targetLinks.Backlinks {
		backlinks[backlink.Anchor] = backlink
	}
	require.True(t, backlinks["Nope"].MissingSection, "backlink to a missing section must say so")
	require.False(t, backlinks["Nope"].Resolved)
	require.False(t, backlinks["Real"].MissingSection)
	require.True(t, backlinks["Real"].Resolved)

	graph, err := service.Graph(ctx, GraphRequest{Topic: "guide"})
	require.NoError(t, err)
	require.Len(t, graph.Edges, 2, "anchored embeds stay separate edges")
	edges := map[string]GraphEdge{}
	for _, edge := range graph.Edges {
		edges[edge.Anchor] = edge
	}
	require.True(t, edges["Nope"].MissingSection)
	require.False(t, edges["Nope"].Resolved)
	require.False(t, edges["Real"].MissingSection)
	require.True(t, edges["Real"].Resolved)

	isolated := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, isolated, ".agents/knowledge/guide/alone.md", wikiPage(
		"alone", "guide", "fact", "Alone", "alone", nil, "# Alone\n\nbody\n"))
	aloneService := NewDigestService(DigestOptions{Files: isolated})
	read, err := aloneService.ReadPage(context.Background(), "alone")
	require.NoError(t, err)
	require.NotNil(t, read.Links, "links must serialize as [] rather than be omitted")
	require.NotNil(t, read.Backlinks)
	require.Len(t, read.Links, 0)
	require.Len(t, read.Backlinks, 0)
}

func TestRebuildIndexRemovesStaleGeneratedTagPagesAndTopicIndexes(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	ctx := context.Background()
	_, err := store.UpsertActive(ctx, testKnowledgeEntry("a", "guide", "Page A", []string{"shared", "stale"}))
	require.NoError(t, err)
	writeRawKnowledge(t, files, ".agents/knowledge/.tags/custom.md", "# Notes\n\nkeep this hand-written file\n")
	require.NoError(t, store.RebuildIndex(ctx))
	require.True(t, files.Exists(".agents/knowledge/.tags/shared.md"))
	require.True(t, files.Exists(".agents/knowledge/.tags/stale.md"))
	require.True(t, files.Exists(".agents/knowledge/guide/index.md"))

	require.NoError(t, store.Archive(ctx, "a"))
	require.NoError(t, store.RebuildIndex(ctx))
	require.False(t, files.Exists(".agents/knowledge/.tags/shared.md"), "tag page with no active entry must be removed")
	require.False(t, files.Exists(".agents/knowledge/.tags/stale.md"))
	require.False(t, files.Exists(".agents/knowledge/guide/index.md"), "topic index with no active entry must be removed")
	require.True(t, files.Exists(".agents/knowledge/.tags/custom.md"), "hand-written file under .tags must stay")
}

func TestReindexStatsReportActiveCounts(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	ctx := context.Background()
	_, err := store.UpsertActive(ctx, testKnowledgeEntry("active", "guide", "Active", []string{"shared"}))
	require.NoError(t, err)
	_, err = store.UpsertActive(ctx, testKnowledgeEntry("archived", "guide", "Archived", []string{"stale"}))
	require.NoError(t, err)
	require.NoError(t, store.Archive(ctx, "archived"))
	service := NewDigestService(DigestOptions{Files: files})

	stats, err := service.Reindex(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, stats.Pages)
	require.Equal(t, 1, stats.ActivePages)
	require.Equal(t, 2, stats.Tags)
	require.Equal(t, 1, stats.ActiveTags)
}

func TestReindexCountsDistinctTagsAndRefreshesGeneratedIndexes(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewMarkdownStore(files, ".agents/knowledge")
	ctx := context.Background()
	_, err := store.UpsertActive(ctx, testKnowledgeEntry("a", "guide", "Page A", []string{"shared"}))
	require.NoError(t, err)
	_, err = store.UpsertActive(ctx, testKnowledgeEntry("b", "guide", "Page B", []string{"shared"}))
	require.NoError(t, err)
	// Written directly so the generated index files lag behind until reindex.
	writeRawKnowledge(t, files, ".agents/knowledge/guide/raw.md", wikiPage(
		"raw", "guide", "fact", "Raw Page", "raw page", []string{"fresh"},
		"# Raw Page\n\nbody\n"))
	require.False(t, files.Exists(".agents/knowledge/.tags/fresh.md"))
	service := NewDigestService(DigestOptions{Files: files})

	stats, err := service.Reindex(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, stats.ActivePages)
	require.Equal(t, 2, stats.Tags, "tags counts distinct tag names, not assignments")
	require.Equal(t, 2, stats.ActiveTags)
	require.True(t, files.Exists(".agents/knowledge/.tags/fresh.md"),
		"reindex must refresh generated tag pages")
	tagIndex, err := files.Read(".agents/knowledge/.tags/index.md")
	require.NoError(t, err)
	require.Contains(t, string(tagIndex), "fresh")
}

func TestVisibleRootsIncludeOwnTreesBeforeDirectoryExists(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	service := NewDigestService(DigestOptions{Files: files})
	scoped := withTestToolScope(context.Background(), "agent-x", "team-y")
	roots := service.visibleRoots(scoped)
	require.Contains(t, roots, ".agents/agents/agent-x/knowledge")
	require.Contains(t, roots, ".agents/teams/team-y/knowledge")
	require.False(t, files.Exists(".agents/agents/agent-x/knowledge"))
}

func TestStripSelfWikiLinks(t *testing.T) {
	id := "fact-self-page-123456"
	body := "See [[fact-self-page-123456|this page]], [[fact-self-page-123456]] and [[other-page]] in `[[fact-self-page-123456]]`."
	got := stripSelfWikiLinks(body, id, "topic")
	require.Equal(t, "See this page, fact-self-page-123456 and [[other-page]] in `[[fact-self-page-123456]]`.", got)
}
