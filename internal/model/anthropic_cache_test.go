package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestAnthropicRequestCacheControlOffIsByteIdentical(t *testing.T) {
	profile := types.ModelProfile{ID: "claude", Name: "claude", BaseURL: "http://test.local", PromptCache: false}
	provider := NewAnthropicProviderWithProfile("key", profile.BaseURL, profile.Name, profile)
	req, err := provider.buildRequest(context.Background(), "claude", []types.Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "hi"},
	}, []types.JSONSchema{{Name: "echo", Type: "object", Properties: map[string]types.JSONProperty{"text": {Type: "string"}}}},
		types.ModelConfig{Model: "claude"}, types.ModelConfig{Model: "claude"}, false)
	require.NoError(t, err)
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	body := string(raw)
	assert.Contains(t, body, `"system":"You are helpful."`)
	assert.NotContains(t, body, "cache_control")

	// An empty system prompt must not become an empty string field.
	reqEmpty, err := provider.buildRequest(context.Background(), "claude", []types.Message{
		{Role: "user", Content: "hi"},
	}, nil, types.ModelConfig{Model: "claude"}, types.ModelConfig{Model: "claude"}, false)
	require.NoError(t, err)
	rawEmpty, err := json.Marshal(reqEmpty)
	require.NoError(t, err)
	assert.NotContains(t, string(rawEmpty), `"system"`)
}

func TestAnthropicRequestCacheControlOnAddsBreakpoints(t *testing.T) {
	profile := types.ModelProfile{ID: "claude", Name: "claude", BaseURL: "http://test.local", PromptCache: true}
	provider := NewAnthropicProviderWithProfile("key", profile.BaseURL, profile.Name, profile)
	req, err := provider.buildRequest(context.Background(), "claude", []types.Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "hi"},
	}, []types.JSONSchema{
		{Name: "first", Type: "object"},
		{Name: "last", Type: "object"},
	}, types.ModelConfig{Model: "claude"}, types.ModelConfig{Model: "claude"}, false)
	require.NoError(t, err)
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	system, ok := decoded["system"].([]any)
	require.True(t, ok, "system must become a content-block array when the breakpoint is on")
	require.Len(t, system, 1)
	block := system[0].(map[string]any)
	assert.Equal(t, "text", block["type"])
	assert.Equal(t, "You are helpful.", block["text"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, block["cache_control"])
	tools, ok := decoded["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 2)
	assert.NotContains(t, tools[0].(map[string]any), "cache_control")
	assert.Equal(t, map[string]any{"type": "ephemeral"}, tools[1].(map[string]any)["cache_control"])
}

func TestAnthropicRequestCacheControlWithoutToolsOrSystem(t *testing.T) {
	profile := types.ModelProfile{ID: "claude", Name: "claude", BaseURL: "http://test.local", PromptCache: true}
	provider := NewAnthropicProviderWithProfile("key", profile.BaseURL, profile.Name, profile)
	req, err := provider.buildRequest(context.Background(), "claude", []types.Message{
		{Role: "user", Content: "hi"},
	}, nil, types.ModelConfig{Model: "claude"}, types.ModelConfig{Model: "claude"}, false)
	require.NoError(t, err)
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "cache_control")
	assert.NotContains(t, string(raw), `"system"`)
}

func TestAnthropicCacheControlFallsBackOnUnsupported400(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies = append(bodies, body)
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "cache_control") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"unsupported parameter: cache_control"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer server.Close()

	profile := types.ModelProfile{ID: "claude", Name: "claude", BaseURL: server.URL, PromptCache: true}
	provider := NewAnthropicProviderWithProfile("key", server.URL, profile.Name, profile)
	resp, err := provider.Chat(context.Background(), []types.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
	}, []types.JSONSchema{{Name: "echo", Type: "object"}}, types.ModelConfig{Model: "claude"})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Text)
	require.Len(t, bodies, 2, "the rejected cache_control request must be retried without the field")
	rawRetry, _ := json.Marshal(bodies[1])
	assert.NotContains(t, string(rawRetry), "cache_control")
	assert.Contains(t, string(rawRetry), "sys", "the system prompt survives without the breakpoint")
}

func TestMergeOverlayCarriesPromptCache(t *testing.T) {
	merged, _ := MergeProfiles(
		[]types.ModelProfile{{ID: "m", Name: "m", PromptCache: true}},
		[]types.ModelProfile{{ID: "m", Name: "m"}},
	)
	require.Len(t, merged, 1)
	assert.True(t, merged[0].PromptCache, "overlayProfile must copy PromptCache like the other booleans")
}

func TestAnthropicUsageNormalizationWithCreationOnly(t *testing.T) {
	resp := anthropicResponse{Usage: struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	}{InputTokens: 100, OutputTokens: 20, CacheReadInputTokens: 0, CacheCreationInputTokens: 50}}
	out := convertAnthropicResponse(resp)
	assert.Equal(t, 150, out.Usage.PromptTokens)
	assert.Equal(t, 170, out.Usage.TotalTokens)
	assert.True(t, out.Usage.CacheReported)
	rate, reported := out.Usage.CacheHitRate()
	assert.True(t, reported)
	assert.Equal(t, 0.0, rate, "cache creation is not a hit: 0 of 150")
}
