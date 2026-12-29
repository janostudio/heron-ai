package knowledge

import (
	"context"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/stretchr/testify/require"
)

// TestDigestServiceLearnStopsAtBudgetAndReportsRemaining pins the full-mode
// budget: once the per-call budget is spent the pass stops before the next
// session and reports the ones left for a later call.
func TestDigestServiceLearnStopsAtBudgetAndReportsRemaining(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{responses: []string{
		digestDoc("fact", "Alpha Fact", "apples grow", []string{"alpha"}),
		digestDoc("fact", "Beta Fact", "zebras run", []string{"beta"}),
		digestDoc("fact", "Gamma Fact", "grapes ripen", []string{"gamma"}),
	}}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "summary-model" },
		LearnBudget:  time.Minute,
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_a", map[string]any{"text": "a"})
	appendDigestEvent(t, writer, "fs_b", map[string]any{"text": "b"})
	appendDigestEvent(t, writer, "fs_c", map[string]any{"text": "c"})

	t0 := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	calls := 0
	service.now = func() time.Time {
		calls++
		if calls == 1 {
			return t0
		}
		return t0.Add(2 * time.Minute)
	}

	result, err := service.Learn(context.Background(), LearnRequest{})
	require.NoError(t, err)
	require.True(t, result.BudgetReached)
	require.Len(t, result.Sessions, 1)
	require.Equal(t, "fs_a", result.Sessions[0].SessionID)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Equal(t, []string{"fs_b", "fs_c"}, result.RemainingSessions)
	require.Equal(t, 1, model.calls)
}

// TestDigestServiceLearnResumesAfterBudget continues the same service after a
// budget stop: the already-learned session is skipped by its checkpoint and the
// remaining sessions are learned.
func TestDigestServiceLearnResumesAfterBudget(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{responses: []string{
		digestDoc("fact", "Alpha Fact", "apples grow", []string{"alpha"}),
		digestDoc("fact", "Beta Fact", "zebras run", []string{"beta"}),
		digestDoc("fact", "Gamma Fact", "grapes ripen", []string{"gamma"}),
	}}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "summary-model" },
		LearnBudget:  time.Minute,
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_a", map[string]any{"text": "a"})
	appendDigestEvent(t, writer, "fs_b", map[string]any{"text": "b"})
	appendDigestEvent(t, writer, "fs_c", map[string]any{"text": "c"})

	t0 := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	calls := 0
	service.now = func() time.Time {
		calls++
		if calls == 1 {
			return t0
		}
		return t0.Add(2 * time.Minute)
	}
	first, err := service.Learn(context.Background(), LearnRequest{})
	require.NoError(t, err)
	require.True(t, first.BudgetReached)
	require.Equal(t, []string{"fs_b", "fs_c"}, first.RemainingSessions)

	// A second call with a clock that does not advance runs to completion.
	service.now = func() time.Time { return t0 }
	second, err := service.Learn(context.Background(), LearnRequest{})
	require.NoError(t, err)
	require.False(t, second.BudgetReached)
	require.Empty(t, second.RemainingSessions)
	require.Len(t, second.Sessions, 3)
	require.Equal(t, LearnStatusNoNewEvents, second.Sessions[0].Status)
	require.Equal(t, LearnStatusLearned, second.Sessions[1].Status)
	require.Equal(t, LearnStatusLearned, second.Sessions[2].Status)
	require.Equal(t, 2, second.Learned)

	progress := NewLearnProgress(files, DigestRootDir)
	for _, sessionID := range []string{"fs_a", "fs_b", "fs_c"} {
		lastSeq, err := progress.LastSeq(sessionID)
		require.NoError(t, err)
		require.Greater(t, lastSeq, int64(0), "session %s should have a checkpoint", sessionID)
	}
}

// TestDigestServiceLearnMaxSessionsCapsOnePass covers the optional count cap:
// one session per call, the rest reported for the next call.
func TestDigestServiceLearnMaxSessionsCapsOnePass(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &digestStubModel{responses: []string{
		digestDoc("fact", "Alpha Fact", "apples grow", []string{"alpha"}),
	}}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "summary-model" },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_a", map[string]any{"text": "a"})
	appendDigestEvent(t, writer, "fs_b", map[string]any{"text": "b"})
	appendDigestEvent(t, writer, "fs_c", map[string]any{"text": "c"})

	result, err := service.Learn(context.Background(), LearnRequest{MaxSessions: 1})
	require.NoError(t, err)
	require.True(t, result.BudgetReached)
	require.Len(t, result.Sessions, 1)
	require.Equal(t, []string{"fs_b", "fs_c"}, result.RemainingSessions)
}
