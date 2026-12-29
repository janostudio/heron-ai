package knowledge

import (
	"strings"
	"testing"
)

// Cases come from model-written frontmatter that failed to parse in
// production: "=" assignment, and title values beginning with YAML indicators.
func TestParseKnowledgeMarkdownNormalizesEqualsAndAtTitle(t *testing.T) {
	cases := []struct {
		name      string
		md        string
		wantTitle string
		wantTopic string
		wantKind  string
	}{
		{
			name:      "title assigned with equals and quoted",
			md:        "---\nkind: fact\ntopic: heron-ai-orchestration\ntitle=\"frontdesk 接待回合（receptionist call）span 命名：checkpoint=tt_<turn_id>:receptionist\"\nsummary: s\nconfidence: high\n---\n\nBody",
			wantTitle: "frontdesk 接待回合（receptionist call）span 命名：checkpoint=tt_<turn_id>:receptionist",
			wantTopic: "heron-ai-orchestration",
			wantKind:  "fact",
		},
		{
			name:      "topic assigned with equals",
			md:        "---\nkind: fact\ntopic=heron-ai-orchestration\ntitle: receptionist 的 agent_session id 形如 fs_<flow_session_id>:frontdesk:receptionist\nsummary: s\nconfidence: high\n---\n\nBody",
			wantTitle: "receptionist 的 agent_session id 形如 fs_<flow_session_id>:frontdesk:receptionist",
			wantTopic: "heron-ai-orchestration",
			wantKind:  "fact",
		},
		{
			name:      "title starts with at sign",
			md:        "---\nkind: fact\ntopic: heron-ai-orchestration\ntitle: @name 用户消息指向 isolated Team 会被 executeTeamTurn 拒绝：@ 路径 activation 无 sessionSeq\nsummary: s\nconfidence: high\n---\n\nBody",
			wantTitle: "@name 用户消息指向 isolated Team 会被 executeTeamTurn 拒绝：@ 路径 activation 无 sessionSeq",
			wantTopic: "heron-ai-orchestration",
			wantKind:  "fact",
		},
		{
			name:      "title containing at signs after text",
			md:        "---\nkind: fact\ntopic: heron-ai-orchestration\ntitle: analyze 团队结论以 @decision … @end 结构化回复封装：含 form/kind/confidence\nsummary: s\nconfidence: high\n---\n\nBody",
			wantTitle: "analyze 团队结论以 @decision … @end 结构化回复封装：含 form/kind/confidence",
			wantTopic: "heron-ai-orchestration",
			wantKind:  "fact",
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
			if draft.Entry.Topic != tc.wantTopic {
				t.Fatalf("topic = %q, want %q", draft.Entry.Topic, tc.wantTopic)
			}
			if draft.Entry.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", draft.Entry.Kind, tc.wantKind)
			}
			if strings.TrimSpace(draft.Entry.Content) == "" {
				t.Fatal("expected body content to be preserved")
			}
		})
	}
}

func TestParseKnowledgeMarkdownNormalizeKeepsValidation(t *testing.T) {
	cases := map[string]string{
		"unknown kind": "---\nkind: opinion\ntopic=t\ntitle=@x\nsummary: s\nconfidence: high\n---\n\nBody",
		"empty body":   "---\nkind: fact\ntopic=t\ntitle=@x\nsummary: s\nconfidence: high\n---\n\n",
	}
	for name, md := range cases {
		if _, err := parseKnowledgeMarkdown(md, "s1"); err == nil {
			t.Fatalf("%s: expected parse error", name)
		}
	}
}
