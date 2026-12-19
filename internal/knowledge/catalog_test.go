package knowledge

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

func writeSeedDoc(t *testing.T, files storage.FileStore, path, frontmatter string) {
	t.Helper()
	content := "---\n" + frontmatter + "---\n\nbody for " + path + "\n"
	require.NoError(t, files.Write(path, []byte(content)))
}

func seedKnowledgeTrees(t *testing.T) storage.FileStore {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writeSeedDoc(t, files, ".agents/knowledge/rule-payment.md",
		"id: rule-payment\nkind: rule\ntopic: payments\ntitle: Payment Rule\nsummary: retry payments\nstatus: active\nkeys: [payment, retry]\nscope:\n  type: flow\n")
	writeSeedDoc(t, files, ".agents/knowledge/fact-other.md",
		"id: fact-other\nkind: fact\ntopic: general\ntitle: Other Fact\nsummary: zebras run\nstatus: active\nkeys: [alpha]\nscope:\n  type: flow\n")
	writeSeedDoc(t, files, ".agents/teams/team-a/knowledge/team-rule.md",
		"id: team-rule\nkind: rule\ntopic: payments\ntitle: Team Rule\nsummary: team payments\nstatus: active\nkeys: [payment]\nscope:\n  type: team\n  teams: [team-a]\n")
	writeSeedDoc(t, files, ".agents/agents/agent-a/knowledge/agent-fact.md",
		"id: agent-fact\nkind: fact\ntopic: secrets\ntitle: Agent Fact\nsummary: private secret\nstatus: active\nkeys: [secret]\nscope:\n  type: agent\n  agents: [agent-a]\n")
	return files
}

func TestListFiltersAndLimits(t *testing.T) {
	files := seedKnowledgeTrees(t)
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	all, err := service.List(ctx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 4, all.Total)
	require.Len(t, all.Entries, 4)

	rules, err := service.List(ctx, ListRequest{Kind: "rule"})
	require.NoError(t, err)
	require.Equal(t, 2, rules.Total)

	query, err := service.List(ctx, ListRequest{Query: "payment"})
	require.NoError(t, err)
	require.Equal(t, 2, query.Total)

	scope, err := service.List(ctx, ListRequest{Scope: "team"})
	require.NoError(t, err)
	require.Equal(t, 1, scope.Total)
	require.Equal(t, "team-a", scope.Entries[0].Owner)

	topic, err := service.List(ctx, ListRequest{Topic: "payments"})
	require.NoError(t, err)
	require.Equal(t, 2, topic.Total)
	require.Equal(t, "payments", topic.Entries[0].Topic)

	limited, err := service.List(ctx, ListRequest{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, 4, limited.Total)
	require.Len(t, limited.Entries, 2)
	require.True(t, limited.Truncated)

	_, err = service.List(ctx, ListRequest{Status: "bogus"})
	require.Error(t, err)
}

func TestListRestrictsVisibilityByToolScope(t *testing.T) {
	files := seedKnowledgeTrees(t)
	service := NewDigestService(DigestOptions{Files: files})
	ctx := context.Background()

	agentCtx := types.WithToolScope(ctx, types.ToolScope{AgentID: "agent-a", TeamID: "team-b"})
	visible, err := service.List(agentCtx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 3, visible.Total, "global entries plus the caller's own agent tree")
	ids := map[string]bool{}
	for _, entry := range visible.Entries {
		ids[entry.ID] = true
	}
	require.True(t, ids["rule-payment"])
	require.True(t, ids["agent-fact"])
	require.False(t, ids["team-rule"], "another team's private entry must not be listed")

	teamCtx := types.WithToolScope(ctx, types.ToolScope{AgentID: "agent-x", TeamID: "team-a"})
	visible, err = service.List(teamCtx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 3, visible.Total)

	operator, err := service.List(ctx, ListRequest{})
	require.NoError(t, err)
	require.Equal(t, 4, operator.Total)
}

func TestCurateDryRunAndApply(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	for _, id := range []string{"entry-a", "entry-b", "entry-c"} {
		writeSeedDoc(t, files, ".agents/knowledge/"+id+".md",
			"id: "+id+"\nkind: fact\ntitle: "+id+"\nsummary: summary "+id+"\nstatus: active\nkeys: ["+id+"]\nscope:\n  type: flow\n")
	}
	model := &digestStubModel{responses: []string{
		`{"operations":[{"op":"archive","id":"entry-a","reason":"obsolete"},{"op":"merge","keep_id":"entry-b","drop_ids":["entry-c"],"reason":"duplicate"},{"op":"archive","id":"entry-missing","reason":"invalid"}]}`,
	}}
	service := NewDigestService(DigestOptions{Files: files, Provider: model})
	ctx := context.Background()

	plan, err := service.Curate(ctx, CurateRequest{})
	require.NoError(t, err)
	require.True(t, plan.DryRun)
	require.Equal(t, 3, plan.Considered)
	require.Len(t, plan.Operations, 2)
	require.Equal(t, "archive", plan.Operations[0].Op)
	require.Equal(t, "entry-a", plan.Operations[0].ID)
	require.Equal(t, "merge", plan.Operations[1].Op)
	require.Equal(t, "entry-b", plan.Operations[1].KeepID)
	require.Equal(t, []string{"entry-c"}, plan.Operations[1].DropIDs)
	require.NotEmpty(t, plan.Errors, "the unknown id must be reported")
	require.Empty(t, plan.Applied)
	require.Equal(t, 1, model.calls)

	store := NewMarkdownStore(files, DigestRootDir)
	entries, err := store.LoadAll(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 3, "dry run must not archive anything")

	model.responses = append(model.responses, model.responses[0])
	applied, err := service.Curate(ctx, CurateRequest{Apply: true})
	require.NoError(t, err)
	require.False(t, applied.DryRun)
	require.ElementsMatch(t, []string{"archive:entry-a", "merge:entry-b<-entry-c"}, applied.Applied)

	entries, err = store.LoadAll(ctx)
	require.NoError(t, err)
	statuses := map[string]string{}
	for _, entry := range entries {
		statuses[entry.ID] = entry.Status
	}
	require.Equal(t, "archived", statuses["entry-a"])
	require.Equal(t, "archived", statuses["entry-c"])
	require.Equal(t, "active", statuses["entry-b"])

	index, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.Contains(t, string(index), "entry-b")
	require.NotContains(t, string(index), "entry-a")
}

func TestCurateRequiresAtLeastTwoEntries(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeSeedDoc(t, files, ".agents/knowledge/only.md",
		"id: only\nkind: fact\ntitle: Only\nsummary: only one\nstatus: active\nkeys: [only]\nscope:\n  type: flow\n")
	model := &digestStubModel{responses: []string{`{"operations":[]}`}}
	service := NewDigestService(DigestOptions{Files: files, Provider: model})

	result, err := service.Curate(context.Background(), CurateRequest{})
	require.NoError(t, err)
	require.Equal(t, 1, result.Considered)
	require.Empty(t, result.Operations)
	require.Equal(t, 0, model.calls)
}

func TestCurateSkipsAmbiguousDuplicateIDs(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeSeedDoc(t, files, ".agents/knowledge/same-id.md",
		"id: same-id\nkind: fact\ntitle: Global Idea\nsummary: global copy\nstatus: active\nkeys: [global]\nscope:\n  type: flow\n")
	writeSeedDoc(t, files, ".agents/teams/team-a/knowledge/same-id.md",
		"id: same-id\nkind: fact\ntitle: Team Idea\nsummary: team copy\nstatus: active\nkeys: [team]\nscope:\n  type: team\n  teams: [team-a]\n")
	model := &digestStubModel{responses: []string{`{"operations":[{"op":"archive","id":"same-id","reason":"duplicate"}]}`}}
	service := NewDigestService(DigestOptions{Files: files, Provider: model})

	result, err := service.Curate(context.Background(), CurateRequest{})
	require.NoError(t, err)
	require.NotEmpty(t, result.Errors)
	require.Empty(t, result.Operations)
	require.Equal(t, 0, model.calls, "ambiguous ids must not reach the model")

	// Both copies must still be active: neither was archived by mistake.
	global, err := NewMarkdownStore(files, DigestRootDir).LoadAll(context.Background())
	require.NoError(t, err)
	require.Len(t, global, 1)
	require.Equal(t, "active", global[0].Status)
	team, err := NewMarkdownStore(files, ".agents/teams/team-a/knowledge").LoadAll(context.Background())
	require.NoError(t, err)
	require.Len(t, team, 1)
	require.Equal(t, "active", team[0].Status)
}

func TestAcquireLockFileExclusiveAndStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "digest.lock")

	release, err := acquireLockFile(path)
	require.NoError(t, err)
	_, err = acquireLockFile(path)
	require.ErrorIs(t, err, ErrDigestBusy)
	release()

	release, err = acquireLockFile(path)
	require.NoError(t, err)
	release()

	// A stale lock is reclaimed.
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("stale"), 0o600))
	old := time.Now().Add(-2 * digestLockStaleAfter)
	require.NoError(t, os.Chtimes(path, old, old))
	release, err = acquireLockFile(path)
	require.NoError(t, err)
	release()
}

func TestDigestServiceFileLockIsCrossInstance(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	first := NewDigestService(DigestOptions{Files: files})
	second := NewDigestService(DigestOptions{Files: files})

	release, err := first.acquireDigestLockFile()
	require.NoError(t, err)
	defer release()

	_, err = second.acquireDigestLockFile()
	require.ErrorIs(t, err, ErrDigestBusy)
}

func TestLockReleaseDoesNotRemoveSuccessorLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "digest.lock")
	releaseOld, err := acquireLockFile(path)
	require.NoError(t, err)

	old := time.Now().Add(-2 * digestLockStaleAfter)
	require.NoError(t, os.Chtimes(path, old, old))

	releaseNew, err := acquireLockFile(path)
	require.NoError(t, err)

	releaseOld()
	_, err = acquireLockFile(path)
	require.ErrorIs(t, err, ErrDigestBusy, "the old holder must not remove its successor's lock")
	releaseNew()
}
