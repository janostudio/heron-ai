package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestContextStatusMessageThresholds(t *testing.T) {
	require.Nil(t, contextStatusMessage(0.10))
	require.Nil(t, contextStatusMessage(0.49))

	consider := contextStatusMessage(0.60)
	require.NotNil(t, consider)
	require.Equal(t, "system", consider.Role)
	require.Contains(t, consider.Content, "<context-status>")
	require.Contains(t, consider.Content, "usage_ratio: 0.60")
	require.Contains(t, consider.Content, "recommended_action: consider_compaction")

	prioritize := contextStatusMessage(0.85)
	require.NotNil(t, prioritize)
	require.Contains(t, prioritize.Content, "recommended_action: prioritize_compaction")
}

func TestContextManagerUsageRatioNeedsKnownWindow(t *testing.T) {
	known := NewContextManager(types.ContextConfig{MaxInputTokens: 1000})
	require.NoError(t, known.AddMessage(types.Message{Role: "user", Content: "hello"}))
	require.Greater(t, known.UsageRatio(), 0.0)

	unknown := NewContextManager(types.ContextConfig{})
	require.NoError(t, unknown.AddMessage(types.Message{Role: "user", Content: "hello"}))
	require.Zero(t, unknown.UsageRatio(), "a ratio against an unknown window is not a fact the model should act on")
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
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "do the task"}}})
	transcripts := &memoryTranscriptStore{}
	loop.transcripts = transcripts
	writer := &fakeSessionWriter{}
	loop.SetSessionWriter(writer)

	_, err := loop.Run(context.Background(), types.AgentConfig{
		Name: "test-agent",
		Context: types.ContextConfig{
			MaxInputTokens: 12,
			// Mechanical compaction keeps the tail-of-turn summarisation from
			// calling the mock model and overwriting the request lastMessages
			// points at.
			Compactor: "mechanical",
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
	require.Contains(t, last.Content, "recommended_action: consider_compaction")

	require.NotEmpty(t, transcripts.saved)
	for _, message := range transcripts.saved[len(transcripts.saved)-1].Messages {
		require.NotContains(t, message.Content, "<context-status>",
			"the status describes one request and must not persist into the conversation")
	}
}
