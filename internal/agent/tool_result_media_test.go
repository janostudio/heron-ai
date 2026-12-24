package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type imageCapableModel struct {
	*mockModelProvider
	supportsImages bool
}

func (m *imageCapableModel) SupportsImages(types.ModelConfig) bool { return m.supportsImages }

func storedScreenshot(id string) types.MediaAttachment {
	return types.MediaAttachment{
		ID:         id,
		Name:       "shot.png",
		MIMEType:   "image/png",
		Kind:       "image",
		SizeBytes:  1024,
		SHA256:     "hash-" + id,
		SourceType: "stored",
		StorageRef: ".agents/data/uploads/" + id,
	}
}

func newImageLoopFixture(t *testing.T, supportsImages bool, responses []types.ChatResponse, result *types.ToolResult) (*TurnLoop, *imageCapableModel, *fakeSessionWriter) {
	t.Helper()
	model := &imageCapableModel{
		mockModelProvider: &mockModelProvider{responses: responses},
		supportsImages:    supportsImages,
	}
	executor := &recordingToolExecutor{result: result}
	loop := NewTurnLoop(
		model,
		executor,
		NewGuardrailChecker(nil, nil),
		NewRouteParser(),
		NewHITLGate(time.Minute),
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hello"}}},
	)
	writer := &fakeSessionWriter{}
	loop.SetSessionWriter(writer)
	return loop, model, writer
}

func TestToolResultImagesFollowTheWholeToolBatch(t *testing.T) {
	loop, model, writer := newImageLoopFixture(t, true, []types.ChatResponse{
		{
			Text: "shooting",
			ToolCalls: []types.ToolCall{
				{ID: "tc-1", Name: "Read"},
				{ID: "tc-2", Name: "Read"},
			},
			Usage: types.TokenUsage{TotalTokens: 10},
		},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, &types.ToolResult{
		Success: true,
		Content: "captured",
		Media:   []types.MediaAttachment{storedScreenshot("media-1")},
	})

	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	_, err := loop.Run(context.Background(), agent, types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	})
	require.NoError(t, err)

	var lastToolIndex = -1
	var imageIndexes []int
	for index, msg := range model.lastMessages {
		if msg.Role == "tool" {
			lastToolIndex = index
		}
		if msg.Role == "user" && len(msg.Parts) > 0 {
			imageIndexes = append(imageIndexes, index)
		}
	}
	require.Len(t, imageIndexes, 1, "one user message carries every image of the batch")
	require.Greater(t, imageIndexes[0], lastToolIndex,
		"the image message arrives after every tool result of the batch, never between them")
	parts := model.lastMessages[imageIndexes[0]].Parts
	require.Len(t, parts, 2)
	for _, part := range parts {
		require.Equal(t, "image", part.Type)
		require.NotNil(t, part.Media)
		require.Equal(t, "media-1", part.Media.ID)
		require.Equal(t, "stored", part.Media.SourceType)
	}

	completed := toolEventsOfType(writer, types.EventToolCallCompleted)
	require.Len(t, completed, 2)
	encoded, err := json.Marshal(completed[0]["media"])
	require.NoError(t, err)
	require.Contains(t, string(encoded), "storage_ref")
	require.NotContains(t, string(encoded), "base64", "events keep references, never image bytes")
}

func TestToolResultImagesDegradeWhenModelRejectsImages(t *testing.T) {
	loop, model, _ := newImageLoopFixture(t, false, []types.ChatResponse{
		{
			Text:      "shooting",
			ToolCalls: []types.ToolCall{{ID: "tc-1", Name: "Read"}},
			Usage:     types.TokenUsage{TotalTokens: 10},
		},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, &types.ToolResult{
		Success: true,
		Content: "captured",
		Media:   []types.MediaAttachment{storedScreenshot("media-1")},
	})

	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	_, err := loop.Run(context.Background(), agent, types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	})
	require.NoError(t, err)

	foundNote := false
	for _, msg := range model.lastMessages {
		require.Empty(t, msg.Parts, "a model without image support must not receive image parts")
		if msg.Role == "tool" {
			require.NotContains(t, msg.Content, "\"data\"")
			foundNote = foundNote || strings.Contains(msg.Content, "image(s) omitted")
		}
	}
	require.True(t, foundNote, "the model must be told that images were omitted")
}

func TestReplayRestoresToolImages(t *testing.T) {
	loop, _, writer := newImageLoopFixture(t, true, []types.ChatResponse{
		{
			Text:      "shooting",
			ToolCalls: []types.ToolCall{{ID: "tc-1", Name: "Read"}},
			Usage:     types.TokenUsage{TotalTokens: 10},
		},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, &types.ToolResult{
		Success: true,
		Content: "captured",
		Media:   []types.MediaAttachment{storedScreenshot("media-1")},
	})

	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	req := types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	}
	_, err := loop.Run(context.Background(), agent, req)
	require.NoError(t, err)
	require.NotEmpty(t, writer.recorded())

	replayed := loop.replayAgentContext(context.Background(), req, []types.Message{{Role: "user", Content: "hello"}})

	toolIndex := -1
	imageIndex := -1
	for index, msg := range replayed {
		if msg.Role == "tool" {
			toolIndex = index
		}
		if msg.Role == "user" && len(msg.Parts) > 0 {
			imageIndex = index
		}
	}
	require.NotEqual(t, -1, imageIndex, "replay must restore the image message")
	require.Greater(t, imageIndex, toolIndex, "the image message follows its tool result")
	require.Equal(t, "image", replayed[imageIndex].Parts[0].Type)
	require.NotNil(t, replayed[imageIndex].Parts[0].Media)
	require.Equal(t, "media-1", replayed[imageIndex].Parts[0].Media.ID)
	require.Equal(t, "stored", replayed[imageIndex].Parts[0].Media.SourceType)
	require.Equal(t, ".agents/data/uploads/media-1", replayed[imageIndex].Parts[0].Media.StorageRef)
}

func TestReplayConversationRestoresToolImages(t *testing.T) {
	loop, _, writer := newImageLoopFixture(t, true, []types.ChatResponse{
		{
			Text:      "shooting",
			ToolCalls: []types.ToolCall{{ID: "tc-1", Name: "Read"}},
			Usage:     types.TokenUsage{TotalTokens: 10},
		},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, &types.ToolResult{
		Success: true,
		Content: "captured",
		Media:   []types.MediaAttachment{storedScreenshot("media-1")},
	})
	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	_, err := loop.Run(context.Background(), agent, types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	})
	require.NoError(t, err)

	conversation := ReplayConversation(writer.recorded(), "ct-1")
	toolIndex := -1
	imageIndex := -1
	for index, msg := range conversation.Messages {
		if msg.Role == "tool" {
			toolIndex = index
		}
		if msg.Role == "user" && len(msg.Parts) > 0 {
			imageIndex = index
		}
	}
	require.NotEqual(t, -1, imageIndex, "the conversation fold must restore the image message")
	require.Greater(t, imageIndex, toolIndex)
	require.Equal(t, "media-1", conversation.Messages[imageIndex].Parts[0].Media.ID)
}

func TestSanitizeImagesDropsForModelWithoutImageSupport(t *testing.T) {
	cm := NewContextManager(types.ContextConfig{MaxInputTokens: 100000})
	part := imageContentParts([]types.MediaAttachment{storedScreenshot("media-1")})
	require.NoError(t, cm.AddMessageContext(context.Background(), types.Message{
		Role: "user", Content: "shot", Parts: part,
	}))
	cm.SanitizeImages(false, DefaultMaxContextImages)
	messages := cm.Messages()
	require.Len(t, messages, 1)
	require.Empty(t, messages[0].Parts)
	require.Contains(t, messages[0].Content, "omitted")
}

func TestRunSanitizesReplayedImagesForModelWithoutImageSupport(t *testing.T) {
	loop, _, writer := newImageLoopFixture(t, true, []types.ChatResponse{
		{
			Text:      "shooting",
			ToolCalls: []types.ToolCall{{ID: "tc-1", Name: "Read"}},
			Usage:     types.TokenUsage{TotalTokens: 10},
		},
		{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
	}, &types.ToolResult{
		Success: true,
		Content: "captured",
		Media:   []types.MediaAttachment{storedScreenshot("media-1")},
	})
	agent := types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	req := types.AgentRequest{
		FlowSessionID: "fs-1", CallID: "call-1", CallTurnID: "ct-1", Attempt: 1,
	}
	_, err := loop.Run(context.Background(), agent, req)
	require.NoError(t, err)

	textModel := &imageCapableModel{
		mockModelProvider: &mockModelProvider{responses: []types.ChatResponse{
			{Text: "done", Usage: types.TokenUsage{TotalTokens: 10}},
		}},
		supportsImages: false,
	}
	loop2 := NewTurnLoop(textModel, &recordingToolExecutor{}, NewGuardrailChecker(nil, nil),
		NewRouteParser(), NewHITLGate(time.Minute), NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hello"}}})
	loop2.SetSessionWriter(writer)
	_, err = loop2.Run(context.Background(), agent, req)
	require.NoError(t, err)

	for _, msg := range textModel.lastMessages {
		require.Empty(t, msg.Parts, "a replayed conversation must not hand images to a text-only model")
	}
}

func TestCollectCarriesTaskMedia(t *testing.T) {
	fixture, collect := newCollectFixture(t)
	task := types.ToolTask{
		ID:            "tool-task-with-image",
		FlowSessionID: "fs-1",
		ToolName:      "Screenshot",
		Status:        types.ToolTaskCompleted,
		Result: &types.ToolResult{
			Success: true,
			Content: "captured",
			Media:   []types.MediaAttachment{storedScreenshot("media-1")},
		},
	}
	require.NoError(t, fixture.taskStore.Save(context.Background(), task))

	result, err := collect.Execute(context.Background(), map[string]any{
		"handles": []any{task.ID},
	})
	require.NoError(t, err)
	require.Len(t, result.Media, 1)
	require.Equal(t, "media-1", result.Media[0].ID)
}

func TestContextTokenEstimatorChargesImages(t *testing.T) {
	estimator := defaultContextTokenEstimator{}
	plain := estimator.EstimateMessages([]types.Message{{Role: "user", Content: "hi"}})
	withImage := estimator.EstimateMessages([]types.Message{{
		Role:    "user",
		Content: "hi",
		Parts:   imageContentParts([]types.MediaAttachment{storedScreenshot("media-1")}),
	}})
	require.Equal(t, defaultImageTokenEstimate, withImage-plain)
	// A part whose Media.Kind is empty still counts as an image, the same way
	// the model converters resolve the kind through part.Type.
	typeOnly := estimator.EstimateMessages([]types.Message{{
		Role:    "user",
		Content: "hi",
		Parts:   []types.ContentPart{{Type: "image", Media: &types.MediaAttachment{StorageRef: ".agents/data/uploads/media-1"}}},
	}})
	require.Equal(t, defaultImageTokenEstimate, typeOnly-plain)
}

func TestTrimImageHistoryDropsOldestImages(t *testing.T) {
	cm := NewContextManager(types.ContextConfig{MaxInputTokens: 100000})
	part := imageContentParts([]types.MediaAttachment{storedScreenshot("media-1")})
	for i := 0; i < 3; i++ {
		require.NoError(t, cm.AddMessageContext(context.Background(), types.Message{
			Role: "user", Content: "shot", Parts: part,
		}))
	}
	cm.TrimImageHistory(2)
	messages := cm.Messages()
	require.Len(t, messages, 3)
	require.Empty(t, messages[0].Parts)
	require.Contains(t, messages[0].Content, "omitted")
	require.NotEmpty(t, messages[1].Parts)
	require.NotEmpty(t, messages[2].Parts)
}
