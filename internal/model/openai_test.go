package model

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestConvertOpenAIResponse_EmptyChoices(t *testing.T) {
	out := convertOpenAIResponse(openAIResponse{})
	assert.Empty(t, out.Text)
	assert.Empty(t, out.Reasoning)
	assert.Empty(t, out.FinishReason)
	assert.Empty(t, out.ToolCalls)
	assert.Equal(t, 0, out.Usage.PromptTokens)
}

func TestConvertOpenAIResponse_UsageAndContent(t *testing.T) {
	var resp openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{
		"choices":[{"message":{"content":"hi","reasoning_content":"think"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28,
		         "prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":1}
	}`), &resp))

	out := convertOpenAIResponse(resp)
	assert.Equal(t, "hi", out.Text)
	assert.Equal(t, "think", out.Reasoning)
	assert.Equal(t, "stop", out.FinishReason)
	assert.Equal(t, 20, out.Usage.PromptTokens)
	assert.Equal(t, 8, out.Usage.CompletionTokens)
	assert.Equal(t, 28, out.Usage.TotalTokens)
	assert.Equal(t, 4, out.Usage.PromptCacheHitTokens)
	assert.Equal(t, 1, out.Usage.PromptCacheMissTokens)
}

func TestConvertOpenAIResponse_PromptTokensDetailsFallback(t *testing.T) {
	var resp openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"prompt_tokens_details":{"cached_tokens":7}}}`), &resp))
	out := convertOpenAIResponse(resp)
	assert.Equal(t, 7, out.Usage.CacheReadInputTokens)
}

func TestConvertOpenAIResponse_ReasoningTokens(t *testing.T) {
	var resp openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"completion_tokens_details":{"reasoning_tokens":3}}}`), &resp))
	out := convertOpenAIResponse(resp)
	assert.Equal(t, 3, out.Usage.ReasoningTokens)
}

func TestConvertOpenAIResponse_ToolCalls(t *testing.T) {
	resp := openAIResponse{
		Choices: []struct {
			Message struct {
				Content          string           `json:"content"`
				ReasoningContent string           `json:"reasoning_content"`
				ToolCalls        []openAIToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		}{
			{
				Message: struct {
					Content          string           `json:"content"`
					ReasoningContent string           `json:"reasoning_content"`
					ToolCalls        []openAIToolCall `json:"tool_calls"`
				}{ToolCalls: []openAIToolCall{
					{ID: "c1", Type: "function", Function: openAIFunctionCall{Name: "f", Arguments: `{"x":1}`}},
				}},
				FinishReason: "tool_calls",
			},
		},
	}
	out := convertOpenAIResponse(resp)
	require.Len(t, out.ToolCalls, 1)
	assert.Equal(t, "c1", out.ToolCalls[0].ID)
	assert.Equal(t, "f", out.ToolCalls[0].Name)
	assert.Equal(t, map[string]any{"x": float64(1)}, out.ToolCalls[0].Arguments)
	assert.Equal(t, "tool_calls", out.FinishReason)
}

func TestConvertOpenAIResponse_ToolCallInvalidJSON(t *testing.T) {
	resp := openAIResponse{
		Choices: []struct {
			Message struct {
				Content          string           `json:"content"`
				ReasoningContent string           `json:"reasoning_content"`
				ToolCalls        []openAIToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		}{
			{
				Message: struct {
					Content          string           `json:"content"`
					ReasoningContent string           `json:"reasoning_content"`
					ToolCalls        []openAIToolCall `json:"tool_calls"`
				}{ToolCalls: []openAIToolCall{
					{ID: "c1", Function: openAIFunctionCall{Name: "f", Arguments: `garbage`}},
				}},
			},
		},
	}
	out := convertOpenAIResponse(resp)
	require.Len(t, out.ToolCalls, 1)
	assert.Equal(t, map[string]any{"_raw": "garbage"}, out.ToolCalls[0].Arguments)
}

// diffIDs/description helpers back the rejection log: they must surface a
// tool_call with no result and a result with no call.
func TestDiffIDs(t *testing.T) {
	assert.Equal(t, []string{"b"}, diffIDs([]string{"a", "b", "c"}, []string{"a", "c"}))
	assert.Empty(t, diffIDs([]string{"a"}, []string{"a"}))
	assert.Empty(t, diffIDs([]string{""}, nil), "blank ids are ignored")
}

func TestLogRejectedRequestDoesNotPanic(t *testing.T) {
	// The logger is a no-op unless wired, but the summarizer must still run
	// over a mixed message list without panicking.
	req := openAIRequest{Messages: []openAIMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []openAIToolCall{{ID: "tc-1", Function: openAIFunctionCall{Name: "Bash"}}}},
		{Role: "tool", ToolCallID: "tc-1"},
		{Role: "tool", ToolCallID: ""}, // orphaned / missing id
	}}
	require.NotPanics(t, func() {
		logRejectedRequest(context.Background(), "rejected", 400, req, []byte(`{"error":{"message":"x"}}`))
	})
}

// A collaborator's output reaches the model as a normal message whose `name`
// says which Team produced it. Without the field the model cannot tell another
// Team's claim from its own earlier output.
func TestOpenAIMessagesCarryParticipantName(t *testing.T) {
	provider := &OpenAIProvider{}
	messages, err := provider.convertMessages(context.Background(), []types.Message{
		{Role: "assistant", TeamID: "owner", Content: "the branch is main"},
		{Role: "assistant", Content: "my own earlier answer"},
		{Role: "user", Content: "查看主分支"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if messages[0].Name != "owner" {
		t.Fatalf("collaborator message must carry its team as name, got %q", messages[0].Name)
	}
	if messages[1].Name != "" || messages[2].Name != "" {
		t.Fatalf("own output and user input must stay unnamed: %#v", messages)
	}

	encoded, err := json.Marshal(messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"name":"owner"`) {
		t.Fatalf("name missing from the wire payload: %s", encoded)
	}
	encoded, err = json.Marshal(messages[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"name"`) {
		t.Fatalf("an empty name must be omitted, not sent blank: %s", encoded)
	}
}

// 流式路径是这个引擎唯一的调用方式，usage 里的缓存字段必须一起搬进来。
// 之前只搬了 prompt/completion/total 三个，于是所有请求的缓存命中都记成 0，
// 看上去像"网关不支持缓存"，其实是没读。
func TestChatStreamCarriesCacheUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3000,\"completion_tokens\":5,\"total_tokens\":3005,\"prompt_cache_hit_tokens\":2816,\"prompt_cache_miss_tokens\":184}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "test-model", types.ModelProfile{
		Name: "test-model", Stream: true,
	})
	response, err := provider.Chat(context.Background(),
		[]types.Message{{Role: "user", Content: "hi"}}, nil,
		types.ModelConfig{Model: "test-model"})
	require.NoError(t, err)

	assert.Equal(t, 3000, response.Usage.PromptTokens)
	assert.Equal(t, 2816, response.Usage.PromptCacheHitTokens)
	assert.Equal(t, 184, response.Usage.PromptCacheMissTokens)
}

// A .txt the model can read as text travelled as a `file` block, which one
// gateway in use answers with 400 "unsupported content type … file". It goes in
// as text instead; a PDF still needs the file block and the profile's consent.
func TestOpenAIConvertContentInlinesTextDocument(t *testing.T) {
	provider := NewOpenAIProvider("key", "http://127.0.0.1:1", "model")
	msg := types.Message{Role: "user", Parts: []types.ContentPart{
		{Type: "text", Text: "读一下这个文件"},
		{Type: "document", Media: &types.MediaAttachment{
			Kind: "document", Name: "hello.txt", MIMEType: "text/plain",
			SourceType: "base64",
			DataBase64: base64.StdEncoding.EncodeToString([]byte("hello\n")),
		}},
	}}

	out, err := provider.convertContent(context.Background(), msg)
	require.NoError(t, err)
	parts, ok := out.([]openAIContentPart)
	require.True(t, ok)
	require.Len(t, parts, 2)
	require.Equal(t, "text", parts[1].Type)
	require.Contains(t, parts[1].Text, `<document name="hello.txt" mime="text/plain">`)
	require.Contains(t, parts[1].Text, "hello")
}

func TestOpenAIConvertContentKeepsBinaryDocumentAsFile(t *testing.T) {
	provider := NewOpenAIProvider("key", "http://127.0.0.1:1", "model")
	msg := types.Message{Role: "user", Parts: []types.ContentPart{{
		Type: "document",
		Media: &types.MediaAttachment{
			Kind: "document", Name: "brief.pdf", MIMEType: "application/pdf",
			SourceType: "base64",
			DataBase64: base64.StdEncoding.EncodeToString([]byte("%PDF-1.4")),
		},
	}}}

	// Undeclared: the profile has not said this gateway takes files.
	_, err := provider.convertContent(context.Background(), msg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not supported by model")

	yes := true
	provider.profile.SupportsDocuments = &yes
	out, err := provider.convertContent(context.Background(), msg)
	require.NoError(t, err)
	parts, ok := out.([]openAIContentPart)
	require.True(t, ok)
	require.Len(t, parts, 1)
	require.Equal(t, "file", parts[0].Type)
	require.Equal(t, "brief.pdf", parts[0].File.Filename)
}

// A zip that has been stored has kind=file: not text to inline, and the file
// block is answered 400 by some gateways, which rejects the whole request. A
// kind=file attachment therefore travels as a text block naming where the bytes
// are on disk and how to read them, instead of a block that may be refused.
func TestOpenAIConvertContentFileKindFallsBackToText(t *testing.T) {
	yes := true
	provider := NewOpenAIProviderWithProfile("key", "http://127.0.0.1:1", "model", types.ModelProfile{
		ID: "model", Name: "model", Protocol: "openai_chat", SupportsDocuments: &yes,
	})
	msg := types.Message{Role: "user", Parts: []types.ContentPart{
		{Type: "text", Text: "看下这个skill"},
		{Type: "file", Media: &types.MediaAttachment{
			Kind: "file", Name: "wecom-ax-ctl-1.0.6.zip", MIMEType: "application/zip",
			SizeBytes: 4342, SourceType: "stored",
			StorageRef: ".agents/data/uploads/b373b5513ae938550091512fcd74253d121fe948783f1bf86aa17c85fb0c6e02",
			DataBase64: base64.StdEncoding.EncodeToString([]byte("PK\x03\x04")),
		}},
	}}

	out, err := provider.convertContent(context.Background(), msg)
	require.NoError(t, err)
	parts, ok := out.([]openAIContentPart)
	require.True(t, ok)
	require.Len(t, parts, 2)
	require.Equal(t, "text", parts[1].Type)
	require.Nil(t, parts[1].File)
	require.Contains(t, parts[1].Text, "wecom-ax-ctl-1.0.6.zip")
	require.Contains(t, parts[1].Text, "application/zip")
	require.Contains(t, parts[1].Text, "4342")
	require.Contains(t, parts[1].Text, ".agents/data/uploads/b373b551")
	require.Contains(t, parts[1].Text, "Bash")
}

type stubMediaResolver struct{ data []byte }

func (r stubMediaResolver) ResolveMedia(_ context.Context, _ types.MediaAttachment) ([]byte, error) {
	return r.data, nil
}

// The transcript keeps the file part an earlier turn sent, and replaying it
// restores its Media through types.ContentPart. A later turn of the same
// conversation must take the same fallback, or the attachment keeps poisoning
// every request.
func TestOpenAIConvertContentReplayedFilePartFallsBackToText(t *testing.T) {
	var part types.ContentPart
	require.NoError(t, json.Unmarshal([]byte(`{"type":"file","file":{
		"filename":"wecom-ax-ctl-1.0.6.zip","mime_type":"application/zip","size_bytes":4342,
		"source_type":"stored",
		"storage_ref":".agents/data/uploads/b373b5513ae938550091512fcd74253d121fe948783f1bf86aa17c85fb0c6e02"}}`), &part))

	yes := true
	provider := NewOpenAIProviderWithProfile("key", "http://127.0.0.1:1", "model", types.ModelProfile{
		ID: "model", Name: "model", Protocol: "openai_chat", SupportsDocuments: &yes,
	})
	provider.SetMediaResolver(stubMediaResolver{data: []byte("PK\x03\x04")})

	out, err := provider.convertContent(context.Background(), types.Message{
		Role: "user", Parts: []types.ContentPart{part},
	})
	require.NoError(t, err)
	plain, ok := out.(string)
	require.True(t, ok, "a lone text part is a string")
	require.Contains(t, plain, "wecom-ax-ctl-1.0.6.zip")
	require.Contains(t, plain, "Bash")
}

// A file attachment that arrived without a name or a stored path still gets an
// answer the model can act on, rather than an empty block.
func TestOpenAIConvertContentFileKindNoticeDefaults(t *testing.T) {
	provider := NewOpenAIProvider("key", "http://127.0.0.1:1", "model")
	out, err := provider.convertContent(context.Background(), types.Message{
		Role: "user", Parts: []types.ContentPart{{
			Type: "file", Media: &types.MediaAttachment{
				Kind: "file", SourceType: "base64",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("PK\x03\x04")),
			},
		}},
	})
	require.NoError(t, err)
	notice, ok := out.(string)
	require.True(t, ok, "a lone text part is a string")
	require.Contains(t, notice, "attachment")
	require.Contains(t, notice, "unknown")
}

// The inline budget follows the model: an 8k-window model cannot take the file a
// 200k one can, and over the budget is an error rather than a silent downgrade to
// a file block the gateway may reject without saying why.
func TestOpenAIInlineBudgetFollowsTheModel(t *testing.T) {
	big := strings.Repeat("hello world\n", 900) // ~10.8KB

	small := NewOpenAIProviderWithProfile("key", "http://127.0.0.1:1", "small", types.ModelProfile{
		ID: "small", Name: "small", Protocol: "openai_chat", MaxInputTokens: 8000,
	})
	msg := types.Message{Role: "user", Parts: []types.ContentPart{{
		Type: "document",
		Media: &types.MediaAttachment{
			Kind: "document", Name: "note.txt", MIMEType: "text/plain",
			SourceType: "base64", DataBase64: base64.StdEncoding.EncodeToString([]byte(big)),
		},
	}}}
	_, err := small.convertContent(context.Background(), msg)
	require.Error(t, err)
	// 8k under the floor: the budget never drops below 8KB.
	require.Contains(t, err.Error(), "exceeds the 8192 bytes this model takes inline")

	large := NewOpenAIProviderWithProfile("key", "http://127.0.0.1:1", "large", types.ModelProfile{
		ID: "large", Name: "large", Protocol: "openai_chat", MaxInputTokens: 200000,
	})
	out, err := large.convertContent(context.Background(), msg)
	require.NoError(t, err)
	// A single text part collapses to a plain string: the request carries the
	// text, not a one-element array.
	plain, ok := out.(string)
	require.True(t, ok, "a lone text part is a string")
	require.Contains(t, plain, "hello world")
}
