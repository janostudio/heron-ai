package knowledge

import (
	"context"
	"errors"
	"testing"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestParseKnowledgeMarkdownRound2QuotesFlowListElements(t *testing.T) {
	md := "---\nschema_version: v1\nkind: procedure\ntopic: heron-ai-orchestration\ntitle: 诊断用户消息路由去向\nsummary: s\nconfidence: high\nkeys: [a: b, plain, c]\ntags: [x, y]\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "procedure", draft.Entry.Kind)
	require.Equal(t, "heron-ai-orchestration", draft.Entry.Topic)
	require.Equal(t, []string{"a: b", "plain", "c"}, draft.Entry.Keys)
}

func TestParseKnowledgeMarkdownRound2SplitsInlineFrontmatter(t *testing.T) {
	md := "--- schema_version: v1 kind: fact topic: repo-registry title: .codebuddy/repos-config.json 是受管仓库登记表：slug、primary 路径、primary_branch summary: 需要定位受管仓库的本地只读副本 confidence: high ---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "fact", draft.Entry.Kind)
	require.Equal(t, "repo-registry", draft.Entry.Topic)
	require.Contains(t, draft.Entry.Title, "repos-config.json")
}

func TestParseKnowledgeMarkdownRound2InlineFrontmatterWithoutClosingFence(t *testing.T) {
	md := "--- schema_version: v1 kind: fact topic: repo-registry title: X summary: s confidence: high\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "fact", draft.Entry.Kind)
	require.Equal(t, "repo-registry", draft.Entry.Topic)
}

func TestParseKnowledgeMarkdownRound2NoDocumentReplyIsSentinel(t *testing.T) {
	for _, md := range []string{"Nothing qualifies.", "(empty)", "（无内容）", "Nothing to emit: the single candidate event only confirms the fact."} {
		_, err := parseKnowledgeMarkdown(md, "s1")
		require.Error(t, err)
		require.True(t, errors.Is(err, errKnowledgeNoDocument), "expected no-document sentinel for %q, got %v", md, err)
	}
}

func TestParseKnowledgeMarkdownRound2FencedBadKindStillFails(t *testing.T) {
	md := "---\nkind: opinion\ntopic: t\ntitle: X\nsummary: s\nconfidence: high\n---\n\nBody"
	_, err := parseKnowledgeMarkdown(md, "s1")
	require.Error(t, err)
	require.False(t, errors.Is(err, errKnowledgeNoDocument))
	require.Contains(t, err.Error(), "invalid or missing kind")
}

func TestParseKnowledgeMarkdownRound2SplitsInlineFieldsAfterTitle(t *testing.T) {
	md := "---\nschema_version: v1\nkind: rule\ntopic: heron-ai-orchestration\ntitle: 入口 team 禁止 isolated；isolated team 必须 inputs.user_message: true summary=\"编写或审查 .agents/flows 配置时必读\"\nconfidence: high\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "rule", draft.Entry.Kind)
	require.Contains(t, draft.Entry.Title, "入口 team 禁止 isolated")
	require.Contains(t, draft.Entry.Summary, "编写或审查")
}

func TestParseKnowledgeMarkdownRound2KeepsFieldMentionInsideValue(t *testing.T) {
	var titles = []string{
		"meta 会话由 source=meta 标记，每个工作区只保留一个",
		"转述后台在跑不可信：Collect status=completed 也可能是零工具调用空转",
		"run_tests.sh 在 scope=changed 下按工具链跑 build/vet/test",
	}
	for _, title := range titles {
		md := "---\nschema_version: v1\nkind: fact\ntopic: t\ntitle: " + title + "\nsummary: 说明 status=idle 何时出现\nconfidence: high\n---\n\nBody"
		draft, err := parseKnowledgeMarkdown(md, "s1")
		require.NoError(t, err)
		require.Equal(t, title, draft.Entry.Title)
		require.Equal(t, "说明 status=idle 何时出现", draft.Entry.Summary)
	}
}

func TestDigestServiceLearnSilentlySkipsNoDocumentReply(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{"Nothing qualifies."}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "chat only"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Empty(t, session.Warnings, "a no-document reply must not warn as unparsable")
	require.Equal(t, 0, result.Learned)
}

func TestParseKnowledgeMarkdownRound2SplitsQuotedFieldPairOnOneLine(t *testing.T) {
	md := "---\nschema_version: v1\nkind: lesson\ntopic: heron-ai-orchestration\ntitle=\"教训：Collect 引用尚未产出的 handle 会以 internal 错误整体失败\" summary=\"前台在本轮内用 Collect 取下游结果时必读\"\nconfidence: high\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "lesson", draft.Entry.Kind)
	require.Contains(t, draft.Entry.Title, "Collect")
	require.Contains(t, draft.Entry.Summary, "前台")
}

func TestParseKnowledgeMarkdownRound2QuotesTitleContainingColonAndMapChar(t *testing.T) {
	md := "---\nschema_version: v1\nkind: fact\ntopic: heron-ai-runtime-errors\ntitle: 400 unsupported content type: file 的根因与修复\nsummary: s\nconfidence: high\n---\n\nBody"
	draft, err := parseKnowledgeMarkdown(md, "s1")
	require.NoError(t, err)
	require.Equal(t, "400 unsupported content type: file 的根因与修复", draft.Entry.Title)
}
