package knowledge

import (
	"context"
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
	responses []string
	calls     int
	configs   []types.ModelConfig
}

func (m *digestStubModel) Chat(_ context.Context, _ []types.Message, _ []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
	m.configs = append(m.configs, config)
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

func digestMarkdown(id, keyword string) string {
	return strings.Join([]string{
		"---",
		"schema_version: v1",
		"kind: fact",
		"id: " + id,
		"scope: flow",
		"status: active",
		"confidence: high",
		"keywords: [" + keyword + "]",
		"---",
		"",
		"# " + id + " title",
		"",
		"## Statement",
		"Distilled statement for " + id + " (" + keyword + ").",
	}, "\n")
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
	model.responses = []string{digestMarkdown("digest-fact", "digest")}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "the build uses make"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Len(t, result.Sessions, 1)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, 1)
	require.Equal(t, "digest-fact", session.Entries[0].ID)
	require.Equal(t, "flow", session.Entries[0].Scope)
	require.Greater(t, session.LastSeq, int64(0))
	require.Equal(t, 1, result.Learned)
	require.Equal(t, 1, model.calls)
	require.Equal(t, "summary-model", model.configs[0].Model)

	store := NewMarkdownStore(files, DigestRootDir)
	entries, err := store.Load(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "digest-fact", entries[0].ID)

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

func TestDigestServiceLearnModelOverride(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{digestMarkdown("digest-fact", "digest")}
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
		strings.Join([]string{
			"---", "id: entry-a", "scope: flow", "keywords: [alpha]", "---", "",
			"# Alpha", "", "Apples grow in orchards.",
		}, "\n"),
		strings.Join([]string{
			"---", "id: entry-b", "scope: flow", "keywords: [beta]", "---", "",
			"# Beta", "", "Zebras run quickly.",
		}, "\n"),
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

func TestDigestServiceLearnSkipsDuplicates(t *testing.T) {
	files, model, service := newDigestFixture(t)
	// The second document uses a different id but overlaps the first entry's
	// keyword, which is what FindDuplicate checks.
	model.responses = []string{
		digestMarkdown("digest-one", "digest"),
		digestMarkdown("digest-two", "digest"),
	}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "first"})

	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)

	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "second"})
	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Len(t, result.Sessions, 1)
	require.Equal(t, LearnStatusNoNewKnowledge, result.Sessions[0].Status)
	require.Equal(t, []string{"digest-one"}, result.Sessions[0].Duplicates)
	require.Equal(t, 2, model.calls)
}

func TestDigestServiceLearnRejectsInvalidSessionID(t *testing.T) {
	_, _, service := newDigestFixture(t)
	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "../escape"})
	require.Error(t, err)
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

func TestDigestServiceGCArchivesExpiredEntriesOnly(t *testing.T) {
	files, _, service := newDigestFixture(t)
	store := NewMarkdownStore(files, DigestRootDir)
	ctx := context.Background()

	expired := strings.Join([]string{
		"---",
		"id: expired-entry",
		"title: Expired",
		"status: active",
		"expires_at: " + time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		"scope:",
		"  type: flow",
		"---",
		"",
		"old fact",
	}, "\n")
	require.NoError(t, files.Write(".agents/knowledge/expired-entry.md", []byte(expired)))
	kept := types.KnowledgeEntry{
		ID:      "kept-entry",
		Title:   "Kept",
		Content: "durable fact",
		Scope:   types.Scope{Type: "flow"},
		Status:  "active",
	}
	require.NoError(t, store.Save(ctx, kept))

	result, err := service.GC(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"expired-entry"}, result.Archived)
	require.Equal(t, 1, result.Count)

	all, err := store.LoadAll(ctx)
	require.NoError(t, err)
	statusByID := map[string]string{}
	for _, entry := range all {
		statusByID[entry.ID] = entry.Status
	}
	require.Equal(t, "archived", statusByID["expired-entry"])
	require.Equal(t, "active", statusByID["kept-entry"])
}

func TestDigestServiceGCWithoutProvider(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	service := NewDigestService(DigestOptions{Files: files})
	result, err := service.GC(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, result.Count)
}
