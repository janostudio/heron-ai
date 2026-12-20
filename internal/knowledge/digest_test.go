package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// digestStubModel returns canned summary documents in order. It records the
// model config it was called with so tests can assert what the service passed.
type digestStubModel struct {
	responses  []string
	calls      int
	configs    []types.ModelConfig
	lastUser   string
	lastSystem string
}

func (m *digestStubModel) Chat(_ context.Context, messages []types.Message, _ []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
	m.configs = append(m.configs, config)
	if len(messages) > 0 {
		m.lastSystem = messages[0].Content
		m.lastUser = messages[len(messages)-1].Content
	}
	text := ""
	if m.calls < len(m.responses) {
		text = m.responses[m.calls]
	} else if len(m.responses) > 0 {
		text = m.responses[len(m.responses)-1]
	}
	m.calls++
	return &types.ChatResponse{Text: text}, nil
}

func (m *digestStubModel) ChatStream(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}

// digestDoc renders a summarizer document in the schema the prompt defines.
func digestDoc(kind, title, summary string, keys []string, extraFrontmatter ...string) string {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = strconv.Quote(key)
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("schema_version: v1\n")
	fmt.Fprintf(&b, "kind: %s\n", kind)
	b.WriteString("topic: general\n")
	fmt.Fprintf(&b, "title: %q\n", title)
	fmt.Fprintf(&b, "summary: %q\n", summary)
	b.WriteString("scope:\n  type: flow\n")
	b.WriteString("confidence: high\n")
	if len(quoted) > 0 {
		fmt.Fprintf(&b, "keys: [%s]\n", strings.Join(quoted, ", "))
	}
	for _, line := range extraFrontmatter {
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n\n## Statement\n%s.\n", title, summary)
	return b.String()
}

func appendDigestEvent(t *testing.T, writer storage.SessionWriter, sessionID string, payload map[string]any) {
	t.Helper()
	_, err := writer.Append(context.Background(), sessionID, storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventAgentModelResponse,
			FlowSessionID: sessionID,
			TeamID:        "team-a",
		},
		Payload: payload,
	})
	require.NoError(t, err)
}

func newDigestFixture(t *testing.T) (storage.FileStore, *digestStubModel, *DigestService) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "summary-model" },
	})
	return files, model, service
}

func TestDigestServiceLearnSavesEntryAndAdvancesCheckpoint(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{digestDoc("rule", "Payment Idempotency", "Use one key per retry", []string{"payment", "idempotency"})}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "the build uses make"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Len(t, result.Sessions, 1)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 1)
	wantID := canonicalEntryID("rule", "Payment Idempotency")
	require.Equal(t, wantID, session.Entries[0].ID)
	require.Equal(t, "rule", session.Entries[0].Kind)
	require.Equal(t, "general", session.Entries[0].Topic)
	require.Equal(t, "flow", session.Entries[0].Scope)
	require.Greater(t, session.LastSeq, int64(0))
	require.Equal(t, 1, result.Learned)
	require.Equal(t, 1, model.calls)
	require.Equal(t, "summary-model", model.configs[0].Model)

	store := NewMarkdownStore(files, DigestRootDir)
	entries, err := store.Load(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, wantID, entries[0].ID)
	require.Equal(t, "rule", entries[0].Kind)
	require.Equal(t, "general", entries[0].Topic)
	require.Equal(t, "Use one key per retry", entries[0].Summary)

	data, err := files.Read(".agents/knowledge/general/" + wantID + ".md")
	require.NoError(t, err)
	require.Contains(t, string(data), "kind: rule")
	require.Contains(t, string(data), "topic: general")
	require.Contains(t, string(data), "summary: Use one key per retry")

	rootIndex, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.Contains(t, string(rootIndex), "[general](general/index.md)")
	topicIndex, err := files.Read(".agents/knowledge/general/index.md")
	require.NoError(t, err)
	require.Contains(t, string(topicIndex), "Payment Idempotency")

	lastSeq, err := NewLearnProgress(files, DigestRootDir).LastSeq("fs_alpha")
	require.NoError(t, err)
	require.Equal(t, session.LastSeq, lastSeq)

	// A second pass sees no events beyond the checkpoint and must not call the
	// model again.
	again, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Len(t, again.Sessions, 1)
	require.Equal(t, LearnStatusNoNewEvents, again.Sessions[0].Status)
	require.Equal(t, 1, model.calls)
}

func TestDigestServiceLearnRepairsFrontmatterWithoutColon(t *testing.T) {
	files, model, service := newDigestFixture(t)
	doc := "---\nschema_version: v1\nkind: fact\ntopic: payments\ntitle Payment Retry\nsummary: s\nscope:\n  type: flow\nconfidence: high\n---\n\n# Different heading\n\nBody"
	model.responses = []string{doc}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 1)
	require.Equal(t, "payments", session.Entries[0].Topic)
	id := canonicalEntryID("fact", "Payment Retry")
	require.True(t, files.Exists(".agents/knowledge/payments/"+id+".md"))
	names, err := files.List(".agents/knowledge")
	require.NoError(t, err)
	for _, name := range names {
		require.False(t, strings.HasPrefix(name, "payments-title"),
			"topic must not absorb the title text")
	}
}

func TestDigestServiceLearnUpdatesExistingEntryOnSameTitle(t *testing.T) {
	files, model, service := newDigestFixture(t)
	doc := digestDoc("rule", "Payment Idempotency", "Use one key per retry", []string{"payment", "idempotency"})
	model.responses = []string{doc}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "first"})

	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, first.Sessions[0].Status)
	id := first.Sessions[0].Entries[0].ID

	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "second"})
	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Contains(t, model.lastUser, "Existing entries", "the summarizer must see the entry it may update")
	require.Contains(t, model.lastUser, id)
	session := second.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 1)
	require.Equal(t, id, session.Entries[0].ID)
	require.Equal(t, "general", session.Entries[0].Topic)
	require.Equal(t, []string{id}, session.Updated)
	require.False(t, files.Exists(".agents/knowledge/general/"+id+".v1.md"))
	require.Equal(t, 2, model.calls)
}

func TestDigestServiceLearnWritesTeamPrivateEntryAndIndex(t *testing.T) {
	files, model, service := newDigestFixture(t)
	doc := strings.Join([]string{
		"---",
		"schema_version: v1",
		"kind: fact",
		"topic: team",
		"title: Team Fact",
		"summary: about the team",
		"scope:",
		"  type: team",
		"confidence: medium",
		"keys: [teamfact]",
		"---",
		"",
		"# Team Fact",
		"",
		"## Statement",
		"Team fact body.",
	}, "\n")
	model.responses = []string{doc}
	writer := storage.NewJSONLSessionWriter(files)
	_, err := writer.Append(context.Background(), "fs_alpha", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: "fs_alpha",
			TeamID:        "team-a",
		},
		Payload: map[string]any{"note": "team context"},
	})
	require.NoError(t, err)

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	entry := result.Sessions[0].Entries[0]
	require.Equal(t, "team", entry.Scope)
	require.Equal(t, "team", entry.Topic)
	entryPath := ".agents/teams/team-a/knowledge/team/" + entry.ID + ".md"
	require.True(t, files.Exists(entryPath), "expected private entry at %s", entryPath)
	require.True(t, files.Exists(".agents/teams/team-a/knowledge/index.md"))
	require.True(t, files.Exists(".agents/teams/team-a/knowledge/team/index.md"))
	require.False(t, files.Exists(".agents/knowledge/"+entry.ID+".md"))
}

func TestDigestServiceLearnHonoursUpdatesField(t *testing.T) {
	files, model, service := newDigestFixture(t)
	writer := storage.NewJSONLSessionWriter(files)
	model.responses = []string{digestDoc("rule", "First Rule", "first summary", []string{"alpha", "alpha-two"})}
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "first"})

	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	existingID := first.Sessions[0].Entries[0].ID

	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "second"})
	model.responses = append(model.responses, digestDoc("fact", "Second Fact", "second summary", []string{"beta", "beta-two"}, "updates: ["+existingID+"]"))
	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, second.Sessions[0].Status)
	require.Len(t, second.Sessions[0].Entries, 1)
	require.Equal(t, existingID, second.Sessions[0].Entries[0].ID)
	require.Equal(t, "general", second.Sessions[0].Entries[0].Topic)
	require.Equal(t, []string{existingID}, second.Sessions[0].Updated)
}

func TestDigestServiceLearnStrictDuplicateReusesExistingID(t *testing.T) {
	files, model, service := newDigestFixture(t)
	writer := storage.NewJSONLSessionWriter(files)
	model.responses = []string{digestDoc("rule", "First Topic", "first summary", []string{"shared-a", "shared-b"})}
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "first"})

	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	existingID := first.Sessions[0].Entries[0].ID

	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "second"})
	model.responses = append(model.responses, digestDoc("rule", "Second Topic", "second summary", []string{"shared-a", "shared-b"}))
	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, second.Sessions[0].Status)
	require.Equal(t, existingID, second.Sessions[0].Entries[0].ID)
	require.Equal(t, []string{existingID}, second.Sessions[0].Updated)
}

func TestDigestServiceLearnModelOverride(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{digestDoc("fact", "Model Fact", "uses override", []string{"alpha"})}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "x"})

	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha", Model: "override-model"})
	require.NoError(t, err)
	require.Len(t, model.configs, 1)
	require.Equal(t, "override-model", model.configs[0].Model)
}

func TestDigestServiceLearnWithoutSessionRunsEverySession(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{
		digestDoc("fact", "Alpha Fact", "apples grow", []string{"alpha", "fruit"}),
		digestDoc("fact", "Beta Fact", "zebras run", []string{"beta", "animal"}),
	}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "a"})
	appendDigestEvent(t, writer, "fs_beta", map[string]any{"text": "b"})

	result, err := service.Learn(context.Background(), LearnRequest{})
	require.NoError(t, err)
	require.Len(t, result.Sessions, 2)
	require.Equal(t, 2, result.Learned)
	require.Equal(t, 2, model.calls)
}

func TestDigestServiceLearnBatchesOversizedInput(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{responses: []string{
		digestDoc("fact", "Batch One", "first batch", []string{"first-batch"}),
		digestDoc("fact", "Batch Two", "second batch", []string{"second-batch"}),
	}}
	service := NewDigestService(DigestOptions{
		Files:          files,
		Provider:       model,
		MaxSourceChars: 50,
		MaxBatchChars:  130,
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "first event payload"})
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "second event payload"})
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "third event payload"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.GreaterOrEqual(t, session.Batches, 2)
	require.Equal(t, session.Batches, model.calls)
	require.Len(t, session.Entries, 2)

	replay, err := writer.Replay(context.Background(), "fs_alpha")
	require.NoError(t, err)
	require.Equal(t, replay.LastSeq, session.LastSeq)
}

func TestDigestServiceLearnEmptyModelOutputIsValid(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{"   \n"}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "chat only"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusNoNewKnowledge, session.Status)
	require.Empty(t, session.Entries)
	require.Equal(t, 1, model.calls)

	lastSeq, err := NewLearnProgress(files, DigestRootDir).LastSeq("fs_alpha")
	require.NoError(t, err)
	require.Greater(t, lastSeq, int64(0))
}

func TestDigestServiceLearnRejectsInvalidSessionID(t *testing.T) {
	_, _, service := newDigestFixture(t)
	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "../escape"})
	require.Error(t, err)
}

func TestDigestServiceLearnDoesNotTouchInvisibleTrees(t *testing.T) {
	files, model, service := newDigestFixture(t)
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/team-entry.md", strings.Join([]string{
		"---",
		"id: team-entry",
		"kind: fact",
		"title: Team Entry",
		"summary: private team fact",
		"status: active",
		"keys: [teamentry]",
		"scope:",
		"  type: team",
		"  teams: [team-a]",
		"---",
		"",
		"team body",
	}, "\n"))

	writer := storage.NewJSONLSessionWriter(files)
	_, err := writer.Append(context.Background(), "fs_team", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: "fs_team",
			TeamID:        "team-a",
		},
		Payload: map[string]any{"note": "team context"},
	})
	require.NoError(t, err)
	model.responses = []string{strings.Join([]string{
		"---",
		"schema_version: v1",
		"kind: fact",
		"topic: team",
		"title: Updated Team Entry",
		"summary: updated",
		"scope:",
		"  type: team",
		"confidence: high",
		"keys: [teamentry2]",
		"updates: [team-entry]",
		"---",
		"",
		"# Updated Team Entry",
		"",
		"## Statement",
		"should not be written",
	}, "\n")}

	ctx := types.WithToolScope(context.Background(), types.ToolScope{AgentID: "meta", TeamID: "meta"})
	result, err := service.Learn(ctx, LearnRequest{SessionID: "fs_team"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Empty(t, session.Entries)
	require.NotEmpty(t, session.Warnings)

	entries, err := NewMarkdownStore(files, ".agents/teams/team-a/knowledge").LoadAll(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "Team Entry", entries[0].Title)
	require.Equal(t, "active", entries[0].Status)
	require.False(t, files.Exists(".agents/knowledge/team-entry.md"))
}

func TestDigestServiceBusyReturnsErrDigestBusy(t *testing.T) {
	_, _, service := newDigestFixture(t)
	service.mu.Lock()
	defer service.mu.Unlock()

	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.ErrorIs(t, err, ErrDigestBusy)
	_, err = service.GC(context.Background())
	require.ErrorIs(t, err, ErrDigestBusy)
}

func writeRawKnowledge(t *testing.T, files storage.FileStore, path, content string) {
	t.Helper()
	require.NoError(t, files.Write(path, []byte(content)))
}

func TestDigestServiceLearnUsesCustomSystemPrompt(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{responses: []string{digestDoc("rule", "Custom Prompt Rule", "summary", []string{"custom"})}}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SystemPrompt: func() string { return "CUSTOM SUMMARIZER RULES" },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Equal(t, "CUSTOM SUMMARIZER RULES", model.lastSystem)
}

func TestDigestServiceLearnReadsSystemPromptFile(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files, ".agents/prompts/learn.md", "FILE SUMMARIZER RULES\n")
	model := &digestStubModel{responses: []string{digestDoc("rule", "File Prompt Rule", "summary", []string{"file"})}}
	service := NewDigestService(DigestOptions{
		Files:            files,
		Provider:         model,
		SystemPromptFile: func() string { return ".agents/prompts/learn.md" },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Equal(t, "FILE SUMMARIZER RULES", model.lastSystem)

	// Inline prompt wins over the file when both resolve non-empty text.
	files2 := storage.NewFileStore(t.TempDir())
	writeRawKnowledge(t, files2, ".agents/prompts/learn.md", "FILE SUMMARIZER RULES\n")
	model2 := &digestStubModel{responses: []string{digestDoc("rule", "Inline Prompt Rule", "summary", []string{"inline"})}}
	service2 := NewDigestService(DigestOptions{
		Files:            files2,
		Provider:         model2,
		SystemPrompt:     func() string { return "INLINE SUMMARIZER RULES" },
		SystemPromptFile: func() string { return ".agents/prompts/learn.md" },
	})
	writer2 := storage.NewJSONLSessionWriter(files2)
	appendDigestEvent(t, writer2, "fs_alpha", map[string]any{"text": "learn this"})
	result, err = service2.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Equal(t, "INLINE SUMMARIZER RULES", model2.lastSystem)
}

func TestDigestServiceLearnPromptFileErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, files storage.FileStore) string
		want  string
	}{
		{
			name: "missing file",
			setup: func(t *testing.T, files storage.FileStore) string {
				return ".agents/prompts/missing.md"
			},
			want: "read knowledge prompt file",
		},
		{
			name: "empty file",
			setup: func(t *testing.T, files storage.FileStore) string {
				writeRawKnowledge(t, files, ".agents/prompts/empty.md", "  \n\t\n")
				return ".agents/prompts/empty.md"
			},
			want: "is empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := storage.NewFileStore(t.TempDir())
			path := tc.setup(t, files)
			model := &digestStubModel{responses: []string{digestDoc("rule", "Never Saved", "summary", []string{"never"})}}
			service := NewDigestService(DigestOptions{
				Files:            files,
				Provider:         model,
				SystemPromptFile: func() string { return path },
			})
			writer := storage.NewJSONLSessionWriter(files)
			appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

			result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
			require.NoError(t, err)
			session := result.Sessions[0]
			require.Equal(t, LearnStatusFailed, session.Status)
			require.Contains(t, session.Error, tc.want)
			require.Equal(t, 0, model.calls)
		})
	}
}

func TestDigestServiceLearnNeverOverwritesNonLearnManagedEntry(t *testing.T) {
	files, model, service := newDigestFixture(t)
	handWritten := "---\nid: handbook\nkind: fact\ntitle: Team Handbook\nsummary: hand-written handbook\nkeys: [\"handbook\", \"rules\"]\nscope:\n  type: all\n---\n\n# Team Handbook\n\nOriginal contract text.\n"
	writeRawKnowledge(t, files, ".agents/knowledge/handbook.md", handWritten)
	doc := digestDoc("fact", "Find Query Semantics", "find matches all terms", []string{"find", "query"}, "updates: [handbook]")
	model.responses = []string{doc}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Contains(t, strings.Join(session.Warnings, "\n"), "not learn-managed")
	require.Empty(t, session.Updated)
	got, err := files.Read(".agents/knowledge/handbook.md")
	require.NoError(t, err)
	require.Equal(t, handWritten, string(got), "hand-written entry must stay untouched")
	require.Len(t, session.Entries, 1)
	require.Equal(t, "general", session.Entries[0].Topic)
}

func TestDigestServiceLearnRepairsGuessedLinkTargets(t *testing.T) {
	files, model, service := newDigestFixture(t)
	targetID := canonicalEntryID("fact", "Target Note")
	require.NotEqual(t, "fact-target-note-aaaaaa", targetID)
	source := digestDoc("fact", "Origin Doc", "origin links target", []string{"origin", "doc"}) +
		"\nSee [[fact-target-note-aaaaaa]], [[fact-target-note]], [[fact-note|short]], and ![[fact-note#Details]].\n" +
		"```\n[[fact-note]]\n```\n"
	target := digestDoc("fact", "Target Note", "target content", []string{"target", "note"})
	model.responses = []string{source + "\n" + layeredSeparator + "\n" + target}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "two notes"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 2)
	sourceID := canonicalEntryID("fact", "Origin Doc")
	data, err := files.Read(".agents/knowledge/general/" + sourceID + ".md")
	require.NoError(t, err)
	require.Contains(t, string(data), "[["+targetID+"]]")
	require.Contains(t, string(data), "[["+targetID+"|short]]")
	require.Contains(t, string(data), "[["+targetID+"#Details]]")
	require.Contains(t, string(data), "```\n[[fact-note]]\n```", "code block links must stay literal")
	require.NotContains(t, string(data), "aaaaaa")
}

func TestDigestServiceLearnWarningsFieldAlwaysPresent(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{digestDoc("rule", "Payment Idempotency", "Use one key per retry", []string{"payment"})}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "learn this"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"warnings":[]`)
}

func TestDigestServiceGCArchivesExpiredEntriesAcrossTrees(t *testing.T) {
	files, _, service := newDigestFixture(t)
	ctx := context.Background()
	expiredAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)

	writeRawKnowledge(t, files, ".agents/knowledge/expired-entry.md", strings.Join([]string{
		"---",
		"id: expired-entry",
		"kind: fact",
		"title: Expired",
		"status: active",
		"expires_at: " + expiredAt,
		"scope:",
		"  type: flow",
		"---",
		"",
		"old fact",
	}, "\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/team-expired.md", strings.Join([]string{
		"---",
		"id: team-expired",
		"kind: fact",
		"title: Team Expired",
		"status: active",
		"expires_at: " + expiredAt,
		"scope:",
		"  type: team",
		"  teams: [team-a]",
		"---",
		"",
		"old team fact",
	}, "\n"))

	store := NewMarkdownStore(files, DigestRootDir)
	require.NoError(t, store.Save(ctx, types.KnowledgeEntry{
		ID:      "kept-entry",
		Kind:    "fact",
		Title:   "Kept",
		Content: "durable fact",
		Scope:   types.Scope{Type: "flow"},
		Status:  "active",
	}))

	result, err := service.GC(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"expired-entry", "team-expired"}, result.Archived)
	require.Equal(t, 2, result.Count)

	all, err := store.LoadAll(ctx)
	require.NoError(t, err)
	statusByID := map[string]string{}
	for _, entry := range all {
		statusByID[entry.ID] = entry.Status
	}
	require.Equal(t, "archived", statusByID["expired-entry"])
	require.Equal(t, "active", statusByID["kept-entry"])

	teamStore := NewMarkdownStore(files, ".agents/teams/team-a/knowledge")
	teamEntries, err := teamStore.LoadAll(ctx)
	require.NoError(t, err)
	require.Len(t, teamEntries, 1)
	require.Equal(t, "archived", teamEntries[0].Status)

	index, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.Contains(t, string(index), "Kept")
	require.NotContains(t, string(index), "Expired")
}

func TestDigestServiceGCRestrictsToCallerScope(t *testing.T) {
	files, _, service := newDigestFixture(t)
	expiredAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/team-expired.md", strings.Join([]string{
		"---",
		"id: team-expired",
		"kind: fact",
		"title: Team Expired",
		"status: active",
		"expires_at: " + expiredAt,
		"scope:",
		"  type: team",
		"  teams: [team-a]",
		"---",
		"",
		"old team fact",
	}, "\n"))

	scoped := types.WithToolScope(context.Background(), types.ToolScope{AgentID: "agent-x", TeamID: "team-b"})
	result, err := service.GC(scoped)
	require.NoError(t, err)
	require.Equal(t, 0, result.Count)

	entries, err := NewMarkdownStore(files, ".agents/teams/team-a/knowledge").LoadAll(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "active", entries[0].Status)

	// Without a tool scope (CLI / HTTP operator) the entry is visible and archived.
	result, err = service.GC(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"team-expired"}, result.Archived)
}

func TestDigestServiceGCWithoutProvider(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	service := NewDigestService(DigestOptions{Files: files})
	result, err := service.GC(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, result.Count)
	require.NotNil(t, result.Warnings)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"warnings":[]`)
}

func TestDigestServiceGCSkipsBrokenRootAndRebuildsIndexes(t *testing.T) {
	files, _, service := newDigestFixture(t)
	ctx := context.Background()
	expiredAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	writeRawKnowledge(t, files, ".agents/knowledge/expired-entry.md", strings.Join([]string{
		"---",
		"id: expired-entry",
		"kind: fact",
		"topic: guide",
		"title: Expired",
		"summary: expired",
		"status: active",
		"expires_at: " + expiredAt,
		"scope:",
		"  type: flow",
		"---",
		"",
		"old fact",
	}, "\n"))
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/broken.md", strings.Join([]string{
		"---",
		"id: broken",
		"kind: fact",
		"topic: guide",
		"title: Broken",
		"status: active",
		"scope:",
		"  type: team",
		"  teams: [team-b]",
		"---",
		"",
		"mismatched scope",
	}, "\n"))
	require.NoError(t, NewMarkdownStore(files, DigestRootDir).Save(ctx, types.KnowledgeEntry{
		ID:      "kept-entry",
		Kind:    "fact",
		Topic:   "guide",
		Title:   "Kept",
		Summary: "kept",
		Content: "durable fact",
		Scope:   types.Scope{Type: "flow"},
		Status:  "active",
	}))

	result, err := service.GC(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"expired-entry"}, result.Archived)
	require.Equal(t, 1, result.Count)
	require.NotEmpty(t, result.Warnings, "the broken team tree must be reported, not fatal")

	index, err := files.Read(".agents/knowledge/index.md")
	require.NoError(t, err)
	require.Contains(t, string(index), "[guide](guide/index.md)")
	topicIndex, err := files.Read(".agents/knowledge/guide/index.md")
	require.NoError(t, err)
	require.Contains(t, string(topicIndex), "Kept", "index rebuild must still run for other roots")
	require.NotContains(t, string(topicIndex), "Expired")
}

func TestDigestServiceLearnDedupesEntriesStripsSelfLinksAndPreviewsWarnings(t *testing.T) {
	files, model, service := newDigestFixture(t)
	title := "Self Link Rule"
	id := canonicalEntryID("fact", title)
	doc1 := fmt.Sprintf("---\nschema_version: v1\nkind: fact\ntopic: general\ntitle: %q\nsummary: first summary\nscope:\n  type: flow\nconfidence: high\n---\n\n# %s\n\nSee [[%s|self]] and [[other-entry]].", title, title, id)
	doc2 := fmt.Sprintf("---\nschema_version: v1\nkind: fact\ntopic: general\ntitle: %q\nsummary: second summary\nscope:\n  type: flow\nconfidence: high\n---\n\n# %s\n\nUpdated body. See [[%s|self]] and [[other-entry]].", title, title, id)
	bad := "---\nschema_version: v1\nkind: opinion\ntopic: general\ntitle: Bad Entry\nsummary: bad\nscope:\n  type: flow\nconfidence: high\n---\n\nBody"
	model.responses = []string{doc1 + "\n---KNOWLEDGE---\n" + doc2 + "\n---KNOWLEDGE---\n" + bad}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "a durable rule"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 1, "same id written twice in one pass must be reported once")
	require.Equal(t, id, session.Entries[0].ID)
	require.Equal(t, []string{id}, session.Updated)
	require.Len(t, session.Warnings, 1)
	require.Contains(t, session.Warnings[0], "skip unparsable knowledge (")
	require.Contains(t, session.Warnings[0], "invalid or missing kind")

	data, err := files.Read(".agents/knowledge/general/" + id + ".md")
	require.NoError(t, err)
	require.Contains(t, string(data), "See self and [[other-entry]]")
	require.NotContains(t, string(data), "[["+id)
}
