package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func strictToolSchema() []types.JSONSchema {
	return []types.JSONSchema{{
		Name: "Team",
		Type: "object",
		Properties: map[string]types.JSONProperty{
			"params": {Type: "object"},
		},
	}}
}

// Tool definitions must not carry the function-level strict flag: a gateway
// that does not short-circuit on it keeps the whole prompt on the cache path,
// and without it the arguments are still normalized on the way in.
func TestOpenAIToolDefinitionsOmitStrict(t *testing.T) {
	var toolsJSON string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		data, err := json.Marshal(body["tools"])
		require.NoError(t, err)
		toolsJSON = string(data)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	defer server.Close()

	profile := types.ModelProfile{ID: "p", Name: "gpt-test", BaseURL: server.URL}
	provider := NewOpenAIProviderWithProfile("key", server.URL, profile.Name, profile)
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{Model: profile.Name})
	require.NoError(t, err)
	require.Contains(t, toolsJSON, `"name":"Team"`)
	require.NotContains(t, toolsJSON, `"strict"`)
}

func TestResponsesToolDefinitionsOmitStrict(t *testing.T) {
	var toolsJSON string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		data, err := json.Marshal(body["tools"])
		require.NoError(t, err)
		toolsJSON = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	}))
	defer server.Close()

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{})
	require.NoError(t, err)
	require.Contains(t, toolsJSON, `"name":"Team"`)
	require.NotContains(t, toolsJSON, `"strict"`)
}
