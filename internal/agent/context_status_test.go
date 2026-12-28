package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestContextStatusMessageThresholds(t *testing.T) {
	// Silent below the threshold: a conversation the engine would not act on
	// has nothing for the model to do about it, and an early hint reads as
	// "wrap the task up".
	require.Nil(t, contextStatusMessage(0.10, 0.90))
	require.Nil(t, contextStatusMessage(0.49, 0.90))
	require.Nil(t, contextStatusMessage(0.84, 0.90))
	require.Nil(t, contextStatusMessage(0.89, 0.90))

	reached := contextStatusMessage(0.90, 0.90)
	require.NotNil(t, reached)
	require.Equal(t, "system", reached.Role)
	require.Contains(t, reached.Content, "<context-status>")
	require.Contains(t, reached.Content, "usage_ratio: 0.90")
	require.Contains(t, reached.Content, "0.90 of the window")
	require.NotContains(t, reached.Content, "consider_compaction")
	require.NotContains(t, reached.Content, "finish the step in hand")

	// The threshold is the configured one, not a fixed ratio.
	require.Nil(t, contextStatusMessage(0.64, 0.65))
	require.NotNil(t, contextStatusMessage(0.65, 0.65))
	require.Nil(t, contextStatusMessage(0.99, 0), "an unknown window carries no status")
}

func TestContextManagerUsageRatioNeedsKnownWindow(t *testing.T) {
	known := NewContextManager(types.ContextConfig{MaxInputTokens: 1000})
	require.NoError(t, known.AddMessage(types.Message{Role: "user", Content: "hello"}))
	require.Greater(t, known.UsageRatio(), 0.0)

	unknown := NewContextManager(types.ContextConfig{})
	require.NoError(t, unknown.AddMessage(types.Message{Role: "user", Content: "hello"}))
	require.Zero(t, unknown.UsageRatio(), "a ratio against an unknown window is not a fact the model should act on")
}

func TestContextManagerCompactionThresholdReportsEffectiveValue(t *testing.T) {
	manager := NewContextManager(types.ContextConfig{MaxInputTokens: 1000})
	require.Equal(t, 0.90, manager.CompactionThreshold(), "default threshold applies when unset")
	manager = NewContextManager(types.ContextConfig{MaxInputTokens: 1000, CompactionThreshold: 0.75})
	require.Equal(t, 0.75, manager.CompactionThreshold())
}

// The status rides at the tail of the request and nowhere else: it describes
// this request's size, so a copy persisted into the conversation or the
// transcript would be read as the current usage long after it changed.
func TestContextStatusReachesTheRequestAndNotTheConversation(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 5}},
	}}
	loop := NewTurnLoop(model, &recordingToolExecutor{}, NewGuardrailChecker(nil, nil), NewRouteParser(),
		NewHITLGate(time.Minute), NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: strings.Repeat("a", 337)}}})
	transcripts := &memoryTranscriptStore{}
	loop.transcripts = transcripts
	writer := &fakeSessionWriter{}
	loop.SetSessionWriter(writer)

	_, err := loop.Run(context.Background(), types.AgentConfig{
		Name: "test-agent",
		Context: types.ContextConfig{
			// A 337-char user message estimates to 90 tokens, exactly 0.90 of
			// 100: at the threshold but not over it, so the request is sent
			// without the engine compacting it first.
			MaxInputTokens: 100,
			Compactor:      "mechanical",
		},
		Loop: types.LoopConfig{MaxRounds: 1},
	}, types.AgentRequest{
		FlowSessionID: "fs-context-status",
		CallID:        "call-1",
		CallTurnID:    "ct-1",
		AgentID:       "test-agent",
		AgentTurnID:   "at-1",
		Attempt:       1,
		ContextBlocks: []types.ContextBlock{{Kind: "input", Text: "do the task"}},
	})
	require.NoError(t, err)

	require.NotEmpty(t, model.lastMessages)
	last := model.lastMessages[len(model.lastMessages)-1]
	require.Equal(t, "system", last.Role)
	require.Contains(t, last.Content, "<context-status>")
	require.Contains(t, last.Content, "usage_ratio:")
	require.Contains(t, last.Content, "0.90 of the window")

	require.NotEmpty(t, transcripts.saved)
	for _, message := range transcripts.saved[len(transcripts.saved)-1].Messages {
		require.NotContains(t, message.Content, "<context-status>",
			"the status describes one request and must not persist into the conversation")
	}
}

// The hint is sent once per compaction cycle: the same band on the next round
// carries nothing new and must stay silent, and the next cycle warns again.
func TestContextStatusMessageOncePerCycle(t *testing.T) {
	manager := NewContextManager(types.ContextConfig{MaxInputTokens: 170})
	// One message: role + 600-char content + fixed overhead estimates to 155
	// tokens, which is 0.91 of 170 — at the compaction threshold.
	require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: strings.Repeat("a", 600)}))

	first := manager.ContextStatusMessage()
	require.NotNil(t, first)
	require.Contains(t, first.Content, "usage_ratio: 0.91")
	require.Nil(t, manager.ContextStatusMessage(), "the same cycle must not repeat the hint")

	require.NoError(t, manager.Reset())
	require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: strings.Repeat("a", 600)}))
	require.NotNil(t, manager.ContextStatusMessage(), "a new cycle warns again")
}
