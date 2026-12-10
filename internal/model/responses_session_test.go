package model

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// captureResponsesHeaders runs one Responses API call against a local server and
// returns the headers the request carried.
func captureResponsesHeaders(t *testing.T, ctx context.Context, provider *ResponsesProvider) http.Header {
	t.Helper()
	headers := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_1","status":"completed","output":[
		  {"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()

	provider.baseURL = server.URL + "/v1"
	_, err := provider.Chat(ctx, []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
	require.NoError(t, err)
	return <-headers
}

// The Responses API is routed per conversation by the same gateways that route
// chat, so the request has to carry the conversation id: without it they answer
// "MissingSessionID" and the model fails on every call.
func TestResponsesProviderSendsRoutingSession(t *testing.T) {
	provider := NewResponsesProvider("test-key", "http://127.0.0.1:1/v1", "demo")
	ctx := types.WithModelSession(context.Background(), "fs_responses_session")

	headers := captureResponsesHeaders(t, ctx, provider)
	require.Equal(t, "fs_responses_session", headers.Get("x-opencode-session"))
	require.Equal(t, "fs_responses_session", headers.Get("x-session-id"))
	require.Equal(t, modelUserAgent, headers.Get("User-Agent"))
}

// A caller with no marked conversation still sends an id — the provider's own
// stable one — instead of an empty header the gateway rejects.
func TestResponsesProviderFallsBackToStableSession(t *testing.T) {
	provider := NewResponsesProvider("test-key", "http://127.0.0.1:1/v1", "demo")

	first := captureResponsesHeaders(t, context.Background(), provider)
	second := captureResponsesHeaders(t, context.Background(), provider)

	id := first.Get("x-opencode-session")
	require.NotEmpty(t, id, "a request without a session must not go out bare")
	require.Equal(t, id, first.Get("x-session-id"))
	require.Equal(t, id, second.Get("x-opencode-session"),
		"the fallback is stable for the life of the provider, not per request")
}
