package knowledge

import (
	"context"
	"strings"
	"testing"
)

func TestSummarizeLayeredSplitsDocuments(t *testing.T) {
	model := &capturingSummarizerModel{text: "```\n---\nkind: fact\nconfidence: high\n---\n\nbody a\n\n---KNOWLEDGE---\n\n---\nkind: rule\nconfidence: low\n---\n\nbody b\n```"}
	s := NewKnowledgeSummarizer(model, "")

	docs, err := s.SummarizeLayered(context.Background(), []LayeredSource{
		{Layer: "flow", Text: "source flow"},
		{Layer: "agent", Text: "source agent"},
	}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("expected 2 documents, got %d: %#v", len(docs), docs)
	}
	if !strings.Contains(docs[0], "body a") || !strings.Contains(docs[1], "body b") {
		t.Fatalf("unexpected split result: %#v", docs)
	}
}

func TestSummarizeLayeredTagsSourcesWithLayer(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizer(model, "")

	_, err := s.SummarizeLayered(context.Background(), []LayeredSource{
		{Layer: "team", Text: "team note"},
	}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}

	joined := strings.Join(func() []string {
		var out []string
		for _, m := range model.lastMessages {
			out = append(out, m.Content)
		}
		return out
	}(), "\n")

	if !strings.Contains(joined, "[layer: team]") {
		t.Fatalf("expected layer tag, got %q", joined)
	}
	if !strings.Contains(joined, "team note") {
		t.Fatalf("expected source text, got %q", joined)
	}
}

func TestSummarizeLayeredUsesCustomSystemPrompt(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizerWithPrompt(model, "", "  CUSTOM SYSTEM PROMPT  ")

	if _, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "x"}}, nil, "", "", ""); err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	if got := model.lastMessages[0].Content; got != "CUSTOM SYSTEM PROMPT" {
		t.Fatalf("system prompt = %q, want custom prompt", got)
	}

	empty := NewKnowledgeSummarizerWithPrompt(model, "", "   ")
	if _, err := empty.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "x"}}, nil, "", "", ""); err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	if got := model.lastMessages[0].Content; got != layeredSummarizerSystemPrompt {
		t.Fatalf("blank custom prompt must fall back to the built-in prompt")
	}
}

func TestSummarizeLayeredEmptySourcesErrors(t *testing.T) {
	model := &capturingSummarizerModel{text: "entry"}
	s := NewKnowledgeSummarizer(model, "")

	_, err := s.SummarizeLayered(context.Background(), nil, nil, "", "", "")
	if err == nil {
		t.Fatal("expected error on empty sources")
	}
	if model.calls != 0 {
		t.Fatalf("expected model not called, got %d calls", model.calls)
	}
}

func TestSummarizeLayeredEmptyOutputReturnsNoDocuments(t *testing.T) {
	model := &capturingSummarizerModel{text: "   "}
	s := NewKnowledgeSummarizer(model, "")

	docs, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "x"}}, nil, "", "", "")
	if err != nil {
		t.Fatalf("empty output must not be an error, got %v", err)
	}
	if len(docs) != 0 {
		t.Fatalf("expected no documents, got %#v", docs)
	}
}

func TestSummarizeLayeredSplitsFrontmatterDocsWithoutSeparator(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nschema_version: v1\nkind: rule\ntopic: guide\ntitle: First\nconfidence: high\n---\n\n# First\n\nbody one\n\n---\nschema_version: v1\nkind: lesson\ntopic: ops\ntitle: Second\nconfidence: medium\n---\n\n# Second\n\nbody two"}
	s := NewKnowledgeSummarizer(model, "")

	docs, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "source"}}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("expected 2 documents, got %d: %#v", len(docs), docs)
	}
	if !strings.Contains(docs[0], "body one") || strings.Contains(docs[0], "body two") {
		t.Fatalf("first doc wrong: %q", docs[0])
	}
	if !strings.Contains(docs[1], "body two") {
		t.Fatalf("second doc wrong: %q", docs[1])
	}
}

func TestSummarizeLayeredKeepsHorizontalRuleInBody(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\ntopic: guide\ntitle: One\nconfidence: high\n---\n\n# One\n\ntext before\n\n---\n\nnot a frontmatter block\n"}
	s := NewKnowledgeSummarizer(model, "")

	docs, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "source"}}, nil, "", "", "")
	if err != nil {
		t.Fatalf("SummarizeLayered: %v", err)
	}
	if len(docs) != 1 || !strings.Contains(docs[0], "not a frontmatter block") {
		t.Fatalf("horizontal rule must not split the document: %#v", docs)
	}
}
