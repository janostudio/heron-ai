package knowledge

import (
	"strings"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestParseKnowledgeMarkdown(t *testing.T) {
	md := `---
schema_version: v1
kind: rule
topic: payments
title: Payment Idempotency
summary: when retrying payments
scope:
  type: flow
confidence: high
keys: [payment, retry, idempotency]
tags: [payments, retry]
expires_at: 2099-01-01T00:00:00Z
updates: [existing-entry]
---

# Payment Idempotency

Retry requests must use the same idempotency key.
`

	draft, err := parseKnowledgeMarkdown(md, "s1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	entry := draft.Entry
	if entry.ID != canonicalEntryID("rule", "Payment Idempotency") {
		t.Fatalf("unexpected derived id %q", entry.ID)
	}
	if entry.SchemaVersion != KnowledgeSchemaVersion || entry.Kind != "rule" {
		t.Fatalf("unexpected schema/kind: %q %q", entry.SchemaVersion, entry.Kind)
	}
	if entry.Topic != "payments" {
		t.Fatalf("expected topic payments, got %q", entry.Topic)
	}
	if entry.Title != "Payment Idempotency" {
		t.Fatalf("expected title, got %q", entry.Title)
	}
	if entry.Summary != "when retrying payments" {
		t.Fatalf("expected summary, got %q", entry.Summary)
	}
	if entry.Confidence != "high" {
		t.Fatalf("expected confidence high, got %q", entry.Confidence)
	}
	if entry.Scope.Type != "flow" {
		t.Fatalf("expected scope flow, got %q", entry.Scope.Type)
	}
	if entry.Status != "active" {
		t.Fatalf("expected status active, got %q", entry.Status)
	}
	if entry.Source != "s1" {
		t.Fatalf("expected source s1, got %q", entry.Source)
	}
	if len(entry.Keys) != 3 {
		t.Fatalf("expected 3 keys, got %v", entry.Keys)
	}
	if len(entry.Tags) != 2 || entry.Tags[0] != "payments" || entry.Tags[1] != "retry" {
		t.Fatalf("expected normalized tags, got %v", entry.Tags)
	}
	if entry.CreatedAt == "" || entry.UpdatedAt == "" {
		t.Fatal("expected timestamps to be set")
	}
	if entry.ExpiresAt != "2099-01-01T00:00:00Z" {
		t.Fatalf("expected expires_at preserved, got %q", entry.ExpiresAt)
	}
	if len(entry.Basis) != 1 || entry.Basis[0].Path != "s1" {
		t.Fatalf("expected basis session ref, got %v", entry.Basis)
	}
	if len(draft.Updates) != 1 || draft.Updates[0] != "existing-entry" {
		t.Fatalf("expected updates preserved, got %v", draft.Updates)
	}
}

func TestParseKnowledgeMarkdownAcceptsScalarScopeAndHeadingTitle(t *testing.T) {
	md := `---
kind: fact
topic: onboarding
confidence: medium
scope: team
---

# Heading Title

Some prose body.
`
	draft, err := parseKnowledgeMarkdown(md, "s1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	entry := draft.Entry
	if entry.Title != "Heading Title" {
		t.Fatalf("expected heading title, got %q", entry.Title)
	}
	if entry.Topic != "onboarding" {
		t.Fatalf("expected topic onboarding, got %q", entry.Topic)
	}
	if entry.Scope.Type != "team" {
		t.Fatalf("expected scalar scope team, got %q", entry.Scope.Type)
	}
	if entry.ID != canonicalEntryID("fact", "Heading Title") {
		t.Fatalf("unexpected derived id %q", entry.ID)
	}
	if entry.Summary == "" {
		t.Fatal("expected a derived summary when frontmatter omits it")
	}
}

func TestParseKnowledgeMarkdownStripsCodeFence(t *testing.T) {
	md := "```markdown\n---\nkind: fact\ntopic: facts\nconfidence: low\ntitle: Fenced\n---\n\nBody text.\n```"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if draft.Entry.Title != "Fenced" {
		t.Fatalf("expected title Fenced, got %q", draft.Entry.Title)
	}
}

func TestParseKnowledgeMarkdownRepairsModelFrontmatter(t *testing.T) {
	cases := []struct {
		name        string
		md          string
		wantTitle   string
		wantSummary string
	}{
		{
			name:        "full-width colon after key",
			md:          "---\nschema_version: v1\nkind: fact\ntopic: t\ntitle: X\nsummary：中文摘要\nscope:\n  type：flow\nconfidence: high\n---\n\nBody",
			wantTitle:   "X",
			wantSummary: "中文摘要",
		},
		{
			name:        "wrapped value line without colon",
			md:          "---\nschema_version: v1\nkind: fact\ntopic: t\ntitle: Wrapped\n Title\nsummary: wrapped summary\nconfidence: high\n---\n\nBody",
			wantTitle:   "Wrapped Title",
			wantSummary: "wrapped summary",
		},
		{
			name:        "unquoted scalar with ascii colon space",
			md:          "---\nschema_version: v1\nkind: fact\ntopic: t\ntitle: X\nsummary: when step: retry\nconfidence: high\n---\n\nBody",
			wantTitle:   "X",
			wantSummary: "when step: retry",
		},
		{
			name:        "known field line missing colon does not fold into topic",
			md:          "---\nschema_version: v1\nkind: fact\ntopic: t\ntitle Some title\nsummary: s\nconfidence: high\n---\n\n# Different heading\n\nBody",
			wantTitle:   "Some title",
			wantSummary: "s",
		},
		{
			name:        "known field with tight colon",
			md:          "---\nschema_version: v1\nkind: fact\ntopic:t\ntitle:Tight\nsummary:s\nconfidence:high\n---\n\nBody",
			wantTitle:   "Tight",
			wantSummary: "s",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			draft, err := parseKnowledgeMarkdown(tc.md, "s1")
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if draft.Entry.Title != tc.wantTitle {
				t.Fatalf("title = %q, want %q", draft.Entry.Title, tc.wantTitle)
			}
			if draft.Entry.Summary != tc.wantSummary {
				t.Fatalf("summary = %q, want %q", draft.Entry.Summary, tc.wantSummary)
			}
			if draft.Entry.Topic != "t" {
				t.Fatalf("topic = %q, want %q", draft.Entry.Topic, "t")
			}
		})
	}
}

func TestParseKnowledgeMarkdownRejectsTopicWithSeparators(t *testing.T) {
	md := "---\nkind: fact\ntopic: \"guide title: x\"\ntitle: X\nsummary: s\nconfidence: high\n---\n\nBody"
	if _, err := parseKnowledgeMarkdown(md, "s1"); err == nil {
		t.Fatal("expected a topic carrying a colon to be rejected")
	}
}

func TestParseKnowledgeMarkdownRejectsInvalidMetadata(t *testing.T) {
	cases := map[string]string{
		"unknown kind":       "---\nkind: opinion\ntopic: t\nconfidence: high\ntitle: X\n---\n\nBody",
		"missing topic":      "---\nkind: fact\nconfidence: high\ntitle: X\n---\n\nBody",
		"missing confidence": "---\nkind: fact\ntopic: t\ntitle: X\n---\n\nBody",
		"unknown confidence": "---\nkind: fact\ntopic: t\nconfidence: certain\ntitle: X\n---\n\nBody",
		"empty body":         "---\nkind: fact\ntopic: t\nconfidence: high\ntitle: X\n---\n\n",
	}
	for name, md := range cases {
		if _, err := parseKnowledgeMarkdown(md, "s1"); err == nil {
			t.Fatalf("%s: expected parse error", name)
		}
	}
}

func TestParseKnowledgeMarkdownDefaultsMissingKindToFact(t *testing.T) {
	md := "---\ntopic: t\nconfidence: high\ntitle: X\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	if err != nil {
		t.Fatalf("missing kind must fall back to fact, got error: %v", err)
	}
	if draft.Entry.Kind != "fact" {
		t.Fatalf("kind = %q, want fact", draft.Entry.Kind)
	}
}

func TestParseKnowledgeMarkdownIgnoresInvalidExpiresAt(t *testing.T) {
	md := "---\nkind: fact\ntopic: t\nconfidence: high\ntitle: X\nexpires_at: not-a-date\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if draft.Entry.ExpiresAt != "" {
		t.Fatalf("expected invalid expires_at to be dropped, got %q", draft.Entry.ExpiresAt)
	}
}

func TestCanonicalEntryIDStable(t *testing.T) {
	first := canonicalEntryID("rule", "Payment Idempotency")
	second := canonicalEntryID("rule", "  payment   idempotency ")
	if first != second {
		t.Fatalf("expected stable id for the same kind and title: %q vs %q", first, second)
	}
	if other := canonicalEntryID("fact", "Payment Idempotency"); other == first {
		t.Fatalf("expected kind to be part of the id, both were %q", first)
	}
	if !strings.HasPrefix(first, "rule-payment-idempotency-") {
		t.Fatalf("unexpected id shape %q", first)
	}
}

// TestShouldArchive pins the GC rule that survived the move to agentic search.
func TestShouldArchive(t *testing.T) {
	now := time.Now().UTC()

	old := now.Add(-16 * 24 * time.Hour).Format(time.RFC3339)
	recent := now.Add(-1 * time.Hour).Format(time.RFC3339)
	future := now.Add(1 * time.Hour).Format(time.RFC3339)

	if !shouldArchive(types.KnowledgeEntry{CreatedAt: recent, ExpiresAt: old}, now) {
		t.Fatal("expected entry with past ExpiresAt to be archived")
	}
	if shouldArchive(types.KnowledgeEntry{CreatedAt: old, ExpiresAt: future}, now) {
		t.Fatal("expected entry with future ExpiresAt to be kept")
	}
	if shouldArchive(types.KnowledgeEntry{CreatedAt: old}, now) {
		t.Fatal("age alone must not archive an entry any more")
	}
	if shouldArchive(types.KnowledgeEntry{CreatedAt: recent}, now) {
		t.Fatal("expected recent entry to be kept")
	}
	if shouldArchive(types.KnowledgeEntry{}, now) {
		t.Fatal("expected an entry with no dates to be kept")
	}
	if shouldArchive(types.KnowledgeEntry{ExpiresAt: "not-a-date"}, now) {
		t.Fatal("an unparsable ExpiresAt must not archive the entry")
	}
}
