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

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// responsesServer answers one Responses API request and hands the body back to
// the test, so both directions of the protocol are asserted.
func responsesServer(t *testing.T, status int, body string) (*httptest.Server, *map[string]any) {
	t.Helper()
	captured := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &captured))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &captured
}

func TestResponsesProviderSendsInputAndReadsText(t *testing.T) {
	server, request := responsesServer(t, http.StatusOK, `{
	  "id": "resp_1",
	  "status": "completed",
	  "output": [{"type": "message", "role": "assistant",
	    "content": [{"type": "output_text", "text": "hello there"}]}],
	  "usage": {"input_tokens": 12, "output_tokens": 3,
	    "input_tokens_details": {"cached_tokens": 8}}
	}`)

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	resp, err := provider.Chat(context.Background(), []types.Message{
		{Role: "system", Content: "be brief"},
		{Role: "user", Content: "hi"},
	}, nil, types.ModelConfig{})
	require.NoError(t, err)

	require.Equal(t, "hello there", resp.Text)
	require.Equal(t, "stop", resp.FinishReason)
	require.Equal(t, 12, resp.Usage.PromptTokens)
	require.Equal(t, 8, resp.Usage.PromptCacheHitTokens)

	// The system prompt travels as instructions, and the turn as an input item:
	// the Responses API has no messages array.
	require.Equal(t, "be brief", (*request)["instructions"])
	input, ok := (*request)["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 1)
	item := input[0].(map[string]any)
	require.Equal(t, "user", item["role"])
}

func TestResponsesProviderReadsFunctionCalls(t *testing.T) {
	server, _ := responsesServer(t, http.StatusOK, `{
	  "status": "completed",
	  "output": [{"type": "function_call", "call_id": "call_9", "name": "read_file",
	    "arguments": "{\"path\":\"a.txt\"}"}],
	  "usage": {"input_tokens": 5, "output_tokens": 2}
	}`)

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	resp, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "read it"}}, nil, types.ModelConfig{})
	require.NoError(t, err)

	require.Len(t, resp.ToolCalls, 1)
	require.Equal(t, "call_9", resp.ToolCalls[0].ID)
	require.Equal(t, "read_file", resp.ToolCalls[0].Name)
	require.Equal(t, "a.txt", resp.ToolCalls[0].Arguments["path"])
	require.Equal(t, "tool_calls", resp.FinishReason)
}

func TestResponsesProviderDeclaresToolsFlat(t *testing.T) {
	server, request := responsesServer(t, http.StatusOK, `{"status":"completed","output":[]}`)

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "x"}},
		[]types.JSONSchema{{
			Name:        "read_file",
			Description: "read a file",
			Type:        "object",
			Properties:  map[string]types.JSONProperty{"path": {Type: "string"}},
			Required:    []string{"path"},
		}}, types.ModelConfig{})
	require.NoError(t, err)

	tools, ok := (*request)["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1)
	tool := tools[0].(map[string]any)
	require.Equal(t, "function", tool["type"])
	require.Equal(t, "read_file", tool["name"], "Responses declares the function flat")
	require.Nil(t, tool["function"], "there is no nested function object in this protocol")
}

func TestResponsesProviderReportsRateLimit(t *testing.T) {
	server, _ := responsesServer(t, http.StatusTooManyRequests,
		`{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit"}}`)

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, types.ModelConfig{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "openai responses")
}

// TestConvertMessagesEmitsTheFunctionCall: the Responses API rejects a
// function_call_output whose function_call is absent, so the assistant turn has
// to contribute its calls before the tool result is appended.
func TestConvertMessagesEmitsTheFunctionCall(t *testing.T) {
	provider := &ResponsesProvider{}
	input, instructions, err := provider.convertMessages(context.Background(), []types.Message{
		{Role: "system", Content: "be brief"},
		{Role: "user", Content: "run uname"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "call_1", Name: "Bash", Arguments: map[string]any{"command": "uname -s"}},
		}},
		{Role: "tool", ToolCallID: "call_1", Content: "Linux"},
	})
	require.NoError(t, err)
	require.Equal(t, "be brief", instructions)
	require.Len(t, input, 3)

	byType := map[string]responsesInputItem{}
	for _, item := range input {
		byType[item.Type] = item
	}

	call, ok := byType["function_call"]
	require.True(t, ok, "the call has to be present or the API rejects its output")
	require.Equal(t, "call_1", call.CallID)
	require.Equal(t, "Bash", call.Name)
	require.JSONEq(t, `{"command":"uname -s"}`, call.Arguments)

	output, ok := byType["function_call_output"]
	require.True(t, ok)
	require.Equal(t, "call_1", output.CallID)
	require.Equal(t, "Linux", output.Output)

	require.Equal(t, "user", input[0].Role, "the transcript keeps its order")
}

// A conversation sent with a document used to fail before it left the process:
// the Responses path had an image branch and nothing else. The API takes the
// file inline, so a base64 attachment becomes one input_file item.
func TestResponsesProviderSendsDocumentAsInputFile(t *testing.T) {
	server, request := responsesServer(t, http.StatusOK, `{
	  "id": "resp_2",
	  "status": "completed",
	  "output": [{"type": "message", "role": "assistant",
	    "content": [{"type": "output_text", "text": "read it"}]}]
	}`)

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	_, err := provider.Chat(context.Background(), []types.Message{{
		Role: "user",
		Parts: []types.ContentPart{{
			Type: "document",
			Media: &types.MediaAttachment{
				Kind:       "document",
				Name:       "brief.pdf",
				MIMEType:   "application/pdf",
				SourceType: "base64",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("%PDF-1.4")),
			},
		}},
	}}, nil, types.ModelConfig{})
	require.NoError(t, err)

	input, ok := (*request)["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 1)
	item := input[0].(map[string]any)
	content, ok := item["content"].([]any)
	require.True(t, ok)
	require.Len(t, content, 1)
	file, ok := content[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "input_file", file["type"])
	require.Equal(t, "brief.pdf", file["filename"])
	require.True(t, strings.HasPrefix(file["file_data"].(string), "data:application/pdf;base64,"),
		file["file_data"])
}
