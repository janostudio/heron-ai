package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type knowledgeStubModel struct {
	text string
}

func (m *knowledgeStubModel) Chat(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (*types.ChatResponse, error) {
	return &types.ChatResponse{Text: m.text}, nil
}

func (m *knowledgeStubModel) ChatStream(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}

func newKnowledgeToolFixture(t *testing.T, doc string) (*KnowledgeTool, storage.FileStore) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:    files,
		Provider: &knowledgeStubModel{text: doc},
	})
	writer := storage.NewJSONLSessionWriter(files)
	_, err := writer.Append(context.Background(), "fs_alpha", storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentModelResponse,
			FlowSessionID: "fs_alpha",
		},
		Payload: map[string]any{"text": "the build uses make"},
	})
	require.NoError(t, err)
	return NewKnowledgeTool(service), files
}

func TestBuildToolSchemasIncludesKnowledge(t *testing.T) {
	loop := &TurnLoop{}
	schemas := loop.buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Knowledge"}},
	})
	require.Len(t, schemas, 1)
	schema := schemas[0]
	require.Equal(t, "Knowledge", schema.Name)
	require.NotEmpty(t, schema.Description)
	require.Contains(t, schema.Required, "action")
	action, ok := schema.Properties["action"]
	require.True(t, ok)
	require.Equal(t, []string{"learn", "gc", "list", "find", "read", "links", "graph", "tags", "reindex", "curate"}, action.Enum)
	for _, property := range []string{"session_id", "model", "scope", "kind", "topic", "tag", "id", "query", "status", "limit", "apply"} {
		require.Contains(t, schema.Properties, property)
	}
}

func TestKnowledgeToolLearnReturnsReport(t *testing.T) {
	doc := strings.Join([]string{
		"---",
		"schema_version: v1",
		"kind: fact",
		"topic: digest",
		"title: Digest Fact",
		"summary: distilled statement",
		"scope:",
		"  type: flow",
		"confidence: high",
		"keys: [digest]",
		"---",
		"",
		"# Digest Fact",
		"",
		"## Statement",
		"Distilled statement.",
	}, "\n")
	tool, files := newKnowledgeToolFixture(t, doc)

	result, err := tool.Execute(context.Background(), map[string]any{
		"action":     "learn",
		"session_id": "fs_alpha",
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.NotEmpty(t, result.Content)

	var report knowledge.LearnResult
	require.NoError(t, json.Unmarshal([]byte(result.Content), &report))
	require.Len(t, report.Sessions, 1)
	require.Equal(t, knowledge.LearnStatusLearned, report.Sessions[0].Status)
	require.Len(t, report.Sessions[0].Entries, 1)
	entry := report.Sessions[0].Entries[0]
	require.Equal(t, "fact", entry.Kind)
	require.Equal(t, "digest", entry.Topic)
	require.True(t, strings.HasPrefix(entry.ID, "fact-digest-fact-"), entry.ID)
	require.True(t, files.Exists(".agents/knowledge/digest/"+entry.ID+".md"))

	// The metadata listing returns the entry without reading the body.
	listResult, err := tool.Execute(context.Background(), map[string]any{"action": "list"})
	require.NoError(t, err)
	require.True(t, listResult.Success, listResult.Error)
	var list knowledge.ListResult
	require.NoError(t, json.Unmarshal([]byte(listResult.Content), &list))
	require.Equal(t, 1, list.Total)
	require.Equal(t, entry.ID, list.Entries[0].ID)
	require.Equal(t, "fact", list.Entries[0].Kind)

	findResult, err := tool.Execute(context.Background(), map[string]any{"action": "find", "query": "digest"})
	require.NoError(t, err)
	require.True(t, findResult.Success, findResult.Error)
	var found knowledge.FindResult
	require.NoError(t, json.Unmarshal([]byte(findResult.Content), &found))
	require.Equal(t, 1, found.TotalClusters)
	require.Equal(t, "digest", found.Clusters[0].Topic)
	require.Equal(t, 1, found.Clusters[0].Matched)

	emptyFind, err := tool.Execute(context.Background(), map[string]any{"action": "find"})
	require.NoError(t, err)
	require.False(t, emptyFind.Success)
}

func TestKnowledgeToolGCReturnsReport(t *testing.T) {
	tool, _ := newKnowledgeToolFixture(t, "unused")
	result, err := tool.Execute(context.Background(), map[string]any{"action": "gc"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	var report knowledge.GCResult
	require.NoError(t, json.Unmarshal([]byte(result.Content), &report))
	require.Equal(t, 0, report.Count)
}

func TestKnowledgeToolRejectsUnknownAction(t *testing.T) {
	tool, _ := newKnowledgeToolFixture(t, "unused")
	result, err := tool.Execute(context.Background(), map[string]any{"action": "explode"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "unknown action")
}

func TestKnowledgeToolCuratePlansWithoutApplying(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	for _, id := range []string{"entry-a", "entry-b"} {
		content := "---\nid: " + id + "\nkind: fact\ntitle: " + id + "\nsummary: summary " + id +
			"\nstatus: active\nkeys: [" + id + "]\nscope:\n  type: flow\n---\n\nbody\n"
		require.NoError(t, files.Write(".agents/knowledge/"+id+".md", []byte(content)))
	}
	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:    files,
		Provider: &knowledgeStubModel{text: `{"operations":[{"op":"archive","id":"entry-a","reason":"obsolete"}]}`},
	})
	tool := NewKnowledgeTool(service)

	result, err := tool.Execute(context.Background(), map[string]any{"action": "curate"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	var report knowledge.CurateResult
	require.NoError(t, json.Unmarshal([]byte(result.Content), &report))
	require.True(t, report.DryRun)
	require.Len(t, report.Operations, 1)
	require.Empty(t, report.Applied)
}

func TestKnowledgeToolWithoutService(t *testing.T) {
	tool := NewKnowledgeTool(nil)
	result, err := tool.Execute(context.Background(), map[string]any{"action": "learn"})
	require.NoError(t, err)
	require.False(t, result.Success)
}

func TestKnowledgeToolWikiActions(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	require.NoError(t, files.Write(".agents/knowledge/guide/a.md", []byte(
		"---\nid: a\nkind: fact\ntopic: guide\ntitle: Page A\nsummary: page a\nstatus: active\ntags: [shared]\nscope:\n  type: flow\n---\n\n# A\n\n![[b]]\n\nSee [[b]].\n",
	)))
	require.NoError(t, files.Write(".agents/knowledge/guide/b.md", []byte(
		"---\nid: b\nkind: fact\ntopic: guide\ntitle: Page B\nsummary: page b\nstatus: active\ntags: [shared]\nscope:\n  type: flow\n---\n\n# B\n\nbody b\n",
	)))
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: files, Provider: &knowledgeStubModel{text: "unused"}})
	tool := NewKnowledgeTool(service)

	readResult, err := tool.Execute(context.Background(), map[string]any{"action": "read", "id": "a"})
	require.NoError(t, err)
	require.True(t, readResult.Success, readResult.Error)
	require.Contains(t, readResult.Content, "body b")

	linksResult, err := tool.Execute(context.Background(), map[string]any{"action": "links", "id": "b"})
	require.NoError(t, err)
	require.True(t, linksResult.Success, linksResult.Error)
	require.Contains(t, linksResult.Content, "backlinks")

	graphResult, err := tool.Execute(context.Background(), map[string]any{"action": "graph"})
	require.NoError(t, err)
	require.True(t, graphResult.Success, graphResult.Error)
	require.Contains(t, graphResult.Content, "Page A")

	tagsResult, err := tool.Execute(context.Background(), map[string]any{"action": "tags"})
	require.NoError(t, err)
	require.True(t, tagsResult.Success, tagsResult.Error)
	require.Contains(t, tagsResult.Content, "shared")

	missing, err := tool.Execute(context.Background(), map[string]any{"action": "read", "id": "missing"})
	require.NoError(t, err)
	require.False(t, missing.Success)
	require.Contains(t, missing.Error, "not found")
}
