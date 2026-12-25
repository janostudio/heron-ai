package knowledge

import (
	"context"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// capturingSummarizerModel captures Chat arguments so tests can assert on the
// request the KnowledgeSummarizer produced.
type capturingSummarizerModel struct {
	calls        int
	lastMessages []types.Message
	lastTools    []types.JSONSchema
	lastConfig   types.ModelConfig
	text         string
	err          error
}

func (m *capturingSummarizerModel) Chat(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
	m.calls++
	m.lastMessages = messages
	m.lastTools = tools
	m.lastConfig = config
	if m.err != nil {
		return nil, m.err
	}
	if m.text == "" {
		m.text = "---\nkind: fact\nconfidence: high\ntitle: T\n---\n\nbody"
	}
	return &types.ChatResponse{Text: m.text}, nil
}

func (m *capturingSummarizerModel) ChatStream(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}

func TestSummarizerBuildsRequestShape(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizer(model, "gpt-x")

	_, err := s.SummarizeLayered(context.Background(), []LayeredSource{
		{Layer: "flow", Text: "source one"},
		{Layer: "team", Text: "source two", Owner: "team-a"},
	}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered returned error: %v", err)
	}

	if model.lastTools != nil {
		t.Fatalf("expected tools nil, got %v", model.lastTools)
	}
	if model.lastConfig.Model != "gpt-x" {
		t.Fatalf("expected config.Model == %q, got %q", "gpt-x", model.lastConfig.Model)
	}
	if model.lastConfig.MaxOutputTokens == nil || *model.lastConfig.MaxOutputTokens != 4096 {
		t.Fatalf("expected MaxOutputTokens=4096, got %v", model.lastConfig.MaxOutputTokens)
	}
	if model.lastConfig.Temperature == nil || *model.lastConfig.Temperature != 0.0 {
		t.Fatalf("expected Temperature=0.0, got %v", model.lastConfig.Temperature)
	}
	if model.lastConfig.Reasoning != nil {
		t.Fatalf("expected Reasoning nil, got %v", model.lastConfig.Reasoning)
	}

	if len(model.lastMessages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(model.lastMessages))
	}
	if model.lastMessages[0].Role != "system" {
		t.Fatalf("expected system role, got %q", model.lastMessages[0].Role)
	}
	if !strings.Contains(model.lastMessages[0].Content, "knowledge summarizer") {
		t.Fatalf("expected system prompt marker, got %q", model.lastMessages[0].Content)
	}
	if !strings.Contains(model.lastMessages[0].Content, "kind: <fact|rule|preference|procedure|decision|lesson>") {
		t.Fatalf("expected frontmatter schema in system prompt, got %q", model.lastMessages[0].Content)
	}
	if strings.Contains(model.lastMessages[0].Content, "sha256") {
		t.Fatalf("prompt must not ask for fabricated hashes, got %q", model.lastMessages[0].Content)
	}
	if model.lastMessages[1].Role != "user" {
		t.Fatalf("expected user role, got %q", model.lastMessages[1].Role)
	}
	if !strings.Contains(model.lastMessages[1].Content, "<candidate_sources>") {
		t.Fatalf("expected user template marker, got %q", model.lastMessages[1].Content)
	}
	if !strings.Contains(model.lastMessages[1].Content, "source one") ||
		!strings.Contains(model.lastMessages[1].Content, "source two") {
		t.Fatalf("expected sources embedded, got %q", model.lastMessages[1].Content)
	}
	if strings.Contains(model.lastMessages[1].Content, "owner name given above") {
		t.Fatalf("owner instruction must be gone: owners are filled by the engine, got %q", model.lastMessages[1].Content)
	}
}

func TestSummarizerIncludesActiveEntries(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizer(model, "")

	_, err := s.SummarizeLayered(context.Background(),
		[]LayeredSource{{Layer: "flow", Text: "source"}},
		[]ActiveEntry{{ID: "existing-1", Kind: "rule", Scope: "flow", Title: "Existing", Summary: "when it applies"}}, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	user := model.lastMessages[1].Content
	if !strings.Contains(user, "Existing entries") || !strings.Contains(user, "id=existing-1") {
		t.Fatalf("expected active entries in the prompt, got %q", user)
	}
}

func TestSummarizerDefaultModelLeavesModelEmpty(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizer(model, "")

	_, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "source"}}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered returned error: %v", err)
	}
	if model.lastConfig.Model != "" {
		t.Fatalf("expected config.Model == \"\", got %q", model.lastConfig.Model)
	}
}

func TestSummarizerNilResponseErrors(t *testing.T) {
	model := &nilSummarizerModel{}
	s := NewKnowledgeSummarizer(model, "")

	_, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "source"}}, nil, "", "", "")
	if err == nil {
		t.Fatalf("expected error on nil response")
	}
}

type nilSummarizerModel struct{}

func (nilSummarizerModel) Chat(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (*types.ChatResponse, error) {
	return nil, nil
}

func (nilSummarizerModel) ChatStream(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}
