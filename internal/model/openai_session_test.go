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

// A gateway that routes per conversation refuses a request without the session
// header ("MissingSessionID: Request is missing x-opencode-session"). The id comes
// from the context the turn loop marks.
func TestChatSendsSessionHeaderFromContext(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider := NewOpenAIProvider("key", server.URL, "demo-model")
	ctx := types.WithModelSession(context.Background(), "fs_demo_session")
	_, err := provider.Chat(ctx, []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
	require.NoError(t, err)

	require.Equal(t, "fs_demo_session", got.Get("x-opencode-session"))
	require.Equal(t, "heron-ai-engine/1.0", got.Get("User-Agent"),
		"the gateway asks clients to identify themselves rather than arrive as a bare HTTP library")
}

// A caller with no conversation (a one-off summarizer) still has to be served:
// the provider answers with its own stable id instead of sending nothing.
func TestChatFallsBackToAStableSessionID(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("x-opencode-session"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider := NewOpenAIProvider("key", server.URL, "demo-model")
	for i := 0; i < 2; i++ {
		_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
		require.NoError(t, err)
	}
	require.Len(t, seen, 2)
	require.NotEmpty(t, seen[0], "the header must never be absent")
	require.Equal(t, seen[0], seen[1],
		"the fallback is stable for the process: a fresh id per call defeats the routing")
}

// The streaming path builds its own request; it needs the same headers.
func TestChatStreamSendsSessionHeader(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "demo-model", types.ModelProfile{
		ID: "demo-model", Name: "demo-model", BaseURL: server.URL, APIKey: "key", Stream: true,
	})
	ctx := types.WithModelSession(context.Background(), "fs_stream_session")
	_, err := provider.Chat(ctx, []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
	require.NoError(t, err)

	require.Equal(t, "fs_stream_session", got.Get("x-opencode-session"))
	require.Equal(t, "text/event-stream", got.Get("Accept"))
}
