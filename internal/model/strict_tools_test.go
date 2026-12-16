package model

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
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

type strictRecorder struct {
	mu     sync.Mutex
	values []bool
}

func (r *strictRecorder) note(value bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values = append(r.values, value)
}

func (r *strictRecorder) recorded() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]bool, len(r.values))
	copy(out, r.values)
	return out
}

// A provider that validates tool schemas rejects strict:true when the schema is
// not strict-conformant. The call is still serviceable in best-effort mode, so
// the flag is dropped for a retry and skipped for later calls on that provider.
func TestOpenAIStrictToolRejectionFallsBackWithoutStrict(t *testing.T) {
	var calls int32
	rec := &strictRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var body struct {
			Tools []struct {
				Function struct {
					Strict bool `json:"strict"`
				} `json:"function"`
			} `json:"tools"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Len(t, body.Tools, 1)
		rec.note(body.Tools[0].Function.Strict)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema for function 'Team': 'additionalProperties' is required to be supplied and to be false.","type":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	defer server.Close()

	profile := types.ModelProfile{ID: "p", Name: "gpt-test", BaseURL: server.URL}
	provider := NewOpenAIProviderWithProfile("key", server.URL, profile.Name, profile)

	resp, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{Model: profile.Name})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Text)
	assert.Equal(t, int32(2), atomic.LoadInt32(&calls))
	assert.Equal(t, []bool{true, false}, rec.recorded(), "the retry drops strict")

	_, err = provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{Model: profile.Name})
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false, false}, rec.recorded(), "later calls skip strict once the provider rejected it")
}

func TestOpenAIStreamStrictToolRejectionFallsBackWithoutStrict(t *testing.T) {
	var calls int32
	rec := &strictRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var body struct {
			Tools []struct {
				Function struct {
					Strict bool `json:"strict"`
				} `json:"function"`
			} `json:"tools"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Len(t, body.Tools, 1)
		rec.note(body.Tools[0].Function.Strict)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema for function 'Team': strict mode requirements are not met","type":"invalid_request_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	profile := types.ModelProfile{ID: "p", Name: "gpt-test", BaseURL: server.URL, Stream: true}
	provider := NewOpenAIProviderWithProfile("key", server.URL, profile.Name, profile)

	resp, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{Model: profile.Name})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Text)
	assert.Equal(t, int32(2), atomic.LoadInt32(&calls))
	assert.Equal(t, []bool{true, false}, rec.recorded())
}

func TestOpenAIStrictToolsDisabledByProfile(t *testing.T) {
	var calls int32
	rec := &strictRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		var body struct {
			Tools []struct {
				Function struct {
					Strict bool `json:"strict"`
				} `json:"function"`
			} `json:"tools"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Len(t, body.Tools, 1)
		rec.note(body.Tools[0].Function.Strict)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	defer server.Close()

	disabled := false
	profile := types.ModelProfile{ID: "p", Name: "gpt-test", BaseURL: server.URL, SupportsStrictTools: &disabled}
	provider := NewOpenAIProviderWithProfile("key", server.URL, profile.Name, profile)
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{Model: profile.Name})
	require.NoError(t, err)
	assert.Equal(t, []bool{false}, rec.recorded(), "an explicit false must skip the flag entirely")
}

func TestResponsesStrictToolRejectionFallsBackWithoutStrict(t *testing.T) {
	var calls int32
	rec := &strictRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var body struct {
			Tools []struct {
				Strict bool `json:"strict"`
			} `json:"tools"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Len(t, body.Tools, 1)
		rec.note(body.Tools[0].Strict)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema for function 'Team': additionalProperties is required to be false","type":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	}))
	defer server.Close()

	provider := NewResponsesProvider("test-key", server.URL+"/v1", "gpt-test")
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, strictToolSchema(), types.ModelConfig{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&calls))
	assert.Equal(t, []bool{true, false}, rec.recorded())
}
