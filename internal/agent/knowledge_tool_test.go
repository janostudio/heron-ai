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
	require.Equal(t, []string{"learn", "gc"}, action.Enum)
	require.Contains(t, schema.Properties, "session_id")
	require.Contains(t, schema.Properties, "model")
}

func TestKnowledgeToolLearnReturnsReport(t *testing.T) {
	doc := strings.Join([]string{
		"---",
		"id: digest-fact",
		"scope: flow",
		"confidence: high",
		"keywords: [digest]",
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
	require.Equal(t, "digest-fact", report.Sessions[0].Entries[0].ID)
	require.True(t, files.Exists(".agents/knowledge/digest-fact.md"))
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

func TestKnowledgeToolWithoutService(t *testing.T) {
	tool := NewKnowledgeTool(nil)
	result, err := tool.Execute(context.Background(), map[string]any{"action": "learn"})
	require.NoError(t, err)
	require.False(t, result.Success)
}
