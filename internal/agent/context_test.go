package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// recordingModelProvider keeps every request the loop handed to the provider so
// a test can compare one round's bytes against the next.
type recordingModelProvider struct {
	responses []types.ChatResponse
	requests  [][]types.Message
}

func (m *recordingModelProvider) Chat(_ context.Context, messages []types.Message, _ []types.JSONSchema, _ types.ModelConfig) (*types.ChatResponse, error) {
	m.requests = append(m.requests, cloneMessages(messages))
	if len(m.responses) == 0 {
		return &types.ChatResponse{Text: "done"}, nil
	}
	next := m.responses[0]
	m.responses = m.responses[1:]
	return &next, nil
}

func (m *recordingModelProvider) ChatStream(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (<-chan types.ChatChunk, error) {
	ch := make(chan types.ChatChunk, 1)
	ch <- types.ChatChunk{Text: "done", Finished: true}
	close(ch)
	return ch, nil
}

type bulkToolExecutor struct{ content string }

func (e *bulkToolExecutor) Execute(_ context.Context, _ string, _ map[string]any) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true, Content: e.content}, nil
}

// TestRequestsByteStableAcrossRounds pins AC-E1: a request the provider has
// already seen must stay a prefix of every later request of the same turn. A
// message the engine rewrites after it was sent moves the common prefix back
// and invalidates the provider prefix cache.
func TestRequestsByteStableAcrossRounds(t *testing.T) {
	big := strings.Repeat("tool-line-0123456789\n", 1000)
	model := &recordingModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{{ID: "c1", Name: "Read", Arguments: map[string]any{"file": "a.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c2", Name: "Read", Arguments: map[string]any{"file": "b.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c3", Name: "Read", Arguments: map[string]any{"file": "c.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c4", Name: "Read", Arguments: map[string]any{"file": "d.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c5", Name: "Read", Arguments: map[string]any{"file": "e.go"}}}},
		{Text: "done"},
	}}
	loop := NewTurnLoop(model, &bulkToolExecutor{content: big}, nil, NewRouteParser(), nil, nil,
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "看看这些文件"}}})

	_, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "stable",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 10},
	}, types.AgentRequest{CallID: "call", AgentID: "stable", AgentTurnID: "turn"})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(model.requests), 3, "need at least three rounds to compare prefixes")

	for round := 1; round < len(model.requests); round++ {
		previous := model.requests[round-1]
		current := model.requests[round]
		require.GreaterOrEqual(t, len(current), len(previous),
			"round %d sent fewer messages than round %d", round, round-1)
		common, firstDiff := compareRequestPrefix(previous, current)
		require.Equal(t, len(previous), common,
			"round %d rewrote message %d of the request round %d had already sent", round, firstDiff, round-1)
	}
}

// TestCompareRequestPrefixReportsFirstDifference pins what the two stats fields
// mean: the length of the shared leading messages, and where the first one that
// changed sits. -1 means the request only appended to the previous one.
func TestCompareRequestPrefixReportsFirstDifference(t *testing.T) {
	base := []types.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "ask"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c1", Name: "Read"}}},
		{Role: "tool", ToolCallID: "c1", Content: "body"},
	}
	appended := append(cloneMessages(base), types.Message{Role: "assistant", Content: "answer"})

	common, firstDiff := compareRequestPrefix(base, appended)
	require.Equal(t, len(base), common)
	require.Equal(t, -1, firstDiff, "an append-only request has no differing message")

	rewritten := cloneMessages(base)
	rewritten[3].Content = "body (trimmed)"
	common, firstDiff = compareRequestPrefix(base, rewritten)
	require.Equal(t, 3, common)
	require.Equal(t, 3, firstDiff, "the rewritten tool result is where the prefix breaks")

	shorter := cloneMessages(base)[:2]
	common, firstDiff = compareRequestPrefix(base, shorter)
	require.Equal(t, 2, common)
	require.Equal(t, 2, firstDiff)
}

// TestMicrocompactLeavesEmittedMessagesAlone covers the boundary: tool output
// that has already been sent keeps its bytes even after it leaves the recent
// window, so the request stays a prefix of the one before it.
func TestMicrocompactLeavesEmittedMessagesAlone(t *testing.T) {
	manager := NewContextManagerWithEstimator(
		types.ContextConfig{MaxInputTokens: 100000, MaxToolOutputChars: 100000},
		charCountEstimator{},
	)
	big := strings.Repeat("line-1\nline-2\nline-3\nline-4\n", 400)
	require.NoError(t, manager.AddMessage(types.Message{Role: "system", Content: "stable"}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: "task"}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "old", Name: "Bash"}}}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "tool", ToolCallID: "old", ToolName: "Bash", Content: big}))

	manager.MarkRequestEmitted()
	sent := manager.Messages()

	for i := 0; i < 4; i++ {
		require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: "later task"}))
		require.NoError(t, manager.AddMessage(types.Message{Role: "assistant", Content: "later answer"}))
	}

	active := manager.Messages()
	require.Equal(t, big, active[3].Content, "a tool result that was already sent must keep its bytes")
	require.Equal(t, sent[3].Content, active[3].Content)
	require.Equal(t, 0, manager.Stats().MicrocompactCount,
		"masking has to wait for output the provider has not seen yet")

	// The boundary clears with the context: a fresh conversation can mask again.
	require.NoError(t, manager.Reset())
	require.NoError(t, manager.AddMessage(types.Message{Role: "system", Content: "stable"}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: "task"}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "old", Name: "Bash"}}}))
	require.NoError(t, manager.AddMessage(types.Message{Role: "tool", ToolCallID: "old", ToolName: "Bash", Content: big}))
	for i := 0; i < 4; i++ {
		require.NoError(t, manager.AddMessage(types.Message{Role: "user", Content: "later task"}))
		require.NoError(t, manager.AddMessage(types.Message{Role: "assistant", Content: "later answer"}))
	}
	require.Contains(t, strings.Join(messageContents(manager.Messages()), "\n"), "microcompacted")
	require.Greater(t, manager.Stats().MicrocompactCount, 0)
}

// TestRequestStatsRecordPrefixCommonAcrossRounds pins AC-E1's observability
// side: consecutive requests of one turn report the shared leading messages,
// and the last one only appends.
func TestRequestStatsRecordPrefixCommonAcrossRounds(t *testing.T) {
	big := strings.Repeat("tool-line-0123456789\n", 1000)
	model := &recordingModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{{ID: "c1", Name: "Read", Arguments: map[string]any{"file": "a.go"}}}},
		{ToolCalls: []types.ToolCall{{ID: "c2", Name: "Read", Arguments: map[string]any{"file": "b.go"}}}},
		{Text: "done"},
	}}
	loop := NewTurnLoop(model, &bulkToolExecutor{content: big}, nil, NewRouteParser(), nil, nil,
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "看看这些文件"}}})

	result, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "stats",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 6},
	}, types.AgentRequest{CallID: "call", AgentID: "stats", AgentTurnID: "turn"})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(result.Requests), 3)

	require.Equal(t, -1, result.Requests[0].FirstDiffIndex, "the first request of a turn has no predecessor")
	previousCommon := -1
	for _, stats := range result.Requests[1:] {
		require.Equal(t, -1, stats.FirstDiffIndex, "round %d only appended", stats.Round)
		require.Greater(t, stats.PrefixCommonMessages, previousCommon,
			"the shared prefix must grow with every round")
		previousCommon = stats.PrefixCommonMessages
	}
}

// TestRequestStatsLocateCrossTurnPrefixBreak records where a rebuilt
// harness_reminder moves the conversation: the next turn's first request
// shares only the messages above the reminder with the transcript it continues.
// The fields exist to measure exactly this, so the break is pinned rather than
// left to be discovered from a flat cache-hit ratio.
func TestRequestStatsLocateCrossTurnPrefixBreak(t *testing.T) {
	loop, _ := newTranscriptLoop(t)
	model := &recordingModelProvider{responses: []types.ChatResponse{{Text: "answer one"}, {Text: "answer two"}}}
	loop.model = model
	loop.toolExecutor = &mockToolExecutor{}
	loop.routeParser = NewRouteParser()
	loop.hooks = NewHookExecutor()
	loop.contextPolicy = NewDefaultContextPolicy()

	reminder := func(age string) types.Message {
		return types.Message{
			Role:      "user",
			Content:   "<system-reminder>\n[任务清单] dev-lead failed " + age + "\n</system-reminder>",
			BlockType: types.BlockTypeHarnessReminder,
		}
	}
	loop.promptRenderer = &mockPromptRenderer{messages: []types.Message{
		{Role: "system", Content: "sys"},
		reminder("15m"),
		{Role: "user", Content: "task"},
	}}

	agent := types.AgentConfig{Name: "receptionist", Model: types.ModelConfig{Model: "test"}, Loop: types.LoopConfig{MaxRounds: 4}}
	first, err := loop.Run(context.Background(), agent, transcriptReq("tt-1"))
	require.NoError(t, err)
	require.Len(t, first.Requests, 1)

	loop.promptRenderer = &mockPromptRenderer{messages: []types.Message{
		{Role: "system", Content: "sys"},
		reminder("18m"),
	}}
	second, err := loop.Run(context.Background(), agent, transcriptReq("tt-2"))
	require.NoError(t, err)
	require.NotEmpty(t, second.Requests)

	require.Equal(t, 1, second.Requests[0].PrefixCommonMessages,
		"only the system prompt is still shared")
	require.Equal(t, 1, second.Requests[0].FirstDiffIndex,
		"the rebuilt reminder is where the prefix breaks")
}
