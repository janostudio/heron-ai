package view

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestProjectFactsCacheRateAndReportedFlag(t *testing.T) {
	// Unreported: zero hit but no cache counters at all -> cache_reported=false.
	unreported := projectFacts(&eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{{
		Usage: types.TokenUsage{PromptTokens: 1200, CompletionTokens: 30},
	}}})
	require.False(t, unreported.CacheReported)
	require.Zero(t, unreported.CacheHitRate)

	// Reported with zero hit: cache_reported=true and rate 0.
	reported := projectFacts(&eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{{
		Usage: types.TokenUsage{PromptTokens: 1200, CompletionTokens: 30, CacheReported: true},
	}}})
	require.True(t, reported.CacheReported)
	require.Zero(t, reported.CacheHitRate)

	// Reported with a hit: rate is hit / PromptTokens, clamped at 100.
	hit := projectFacts(&eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{{
		Usage: types.TokenUsage{PromptTokens: 200, CacheReadInputTokens: 250, CacheReported: true},
	}}})
	require.True(t, hit.CacheReported)
	require.Equal(t, 100.0, hit.CacheHitRate)

	// Legacy record (no flag) with a cache counter still counts as reported.
	legacy := projectFacts(&eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{{
		Usage: types.TokenUsage{PromptTokens: 400, PromptCacheHitTokens: 100},
	}}})
	require.True(t, legacy.CacheReported)
	require.Equal(t, 25.0, legacy.CacheHitRate)
}

func TestTurnUsageViewCarriesCacheReportedAndRate(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Seq: 1, Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_u"},
			Payload: map[string]any{"input": "hi"}},
		teamEvent(2, types.EventTeamSessionCreated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"team_session": map[string]any{"id": "fs_test_session:worker:1", "team_id": "worker", "lifecycle": "isolated", "task_key": "task-a", "status": "running"},
		}),
		teamEvent(3, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"input": "do"}),
		teamEvent(4, types.EventTeamTurnEnded, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"stop_reason": "end_turn"}),
		teamEvent(5, types.EventFlowTurnEnded, "", "ft_a", "", "", at, map[string]any{"origin": "tool"}),
		{EventHeader: types.EventHeader{Seq: 6, Type: types.EventFlowTurnEnded, FlowSessionID: "fs_test_session", FlowTurnID: "ft_u"},
			Payload: map[string]any{"origin": "user", "reply": "ok"}},
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_u", Origin: "user", Input: "hi", Usage: types.TokenUsage{PromptTokens: 100, CompletionTokens: 10}},
			{FlowTurnID: "ft_a", Origin: "tool", CausedBy: "ft_u", Usage: types.TokenUsage{PromptTokens: 200, CompletionTokens: 20, CacheReported: true}},
		},
	}
	thread := buildTaskThreads(facts)["task-a"]
	require.NotNil(t, thread)
	page := buildTurnPageView(facts, recordPageOptions{
		TurnsLimit: 5, MaxEvents: defaultTurnEvents, MaxBytes: defaultTurnBytes,
		TaskKey: "task-a", taskThread: thread,
	}, nil)
	turnUsage, ok := page["turn_usage"].(map[string]any)
	require.True(t, ok)
	entry, ok := turnUsage["ft_a"].(map[string]any)
	require.True(t, ok)
	usage, ok := entry["usage"].(turnUsageView)
	require.True(t, ok)
	assert.True(t, usage.CacheReported)
	assert.Equal(t, 0.0, usage.CacheHitRate)

	// The unreported turn stays unreported.
	usageView := newTurnUsageView(types.TokenUsage{PromptTokens: 100, CompletionTokens: 10})
	assert.False(t, usageView.CacheReported)
}
