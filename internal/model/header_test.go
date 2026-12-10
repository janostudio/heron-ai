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

// Gateways ask for their own headers — a referer, a tenant id, a routing session —
// and every one of them used to need a code change. A profile can now say what it
// needs, including values that only exist at request time.
func TestChatSendsProfileHeaders(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "demo-model", types.ModelProfile{
		ID: "demo-model", Name: "demo-model", BaseURL: server.URL, APIKey: "key",
		Headers: map[string]string{
			"HTTP-Referer":      "https://example.com",
			"X-Title":           "heron",
			"x-session-affinity": "{{session_id}}",
			"x-tenant":          "tenant-7",
		},
	})
	ctx := types.WithModelSession(context.Background(), "fs_header_session")
	_, err := provider.Chat(ctx, []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
	require.NoError(t, err)

	require.Equal(t, "https://example.com", got.Get("HTTP-Referer"))
	require.Equal(t, "heron", got.Get("X-Title"))
	require.Equal(t, "tenant-7", got.Get("x-tenant"))
	require.Equal(t, "fs_header_session", got.Get("x-session-affinity"),
		"{{session_id}} carries the conversation the request belongs to")
	require.Equal(t, "Bearer key", got.Get("Authorization"), "protocol headers are not replaced by config")
}

// A configured header may override a protocol default: a gateway that wants the
// key in its own header instead of Authorization is configuration, not a fork.
func TestProfileHeaderOverridesProtocolDefault(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "demo-model", types.ModelProfile{
		ID: "demo-model", Name: "demo-model", BaseURL: server.URL, APIKey: "key",
		Headers: map[string]string{"api-key": "{{api_key}}", "Authorization": ""},
	})
	_, err := provider.Chat(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil, types.ModelConfig{})
	require.NoError(t, err)
	require.Equal(t, "key", got.Get("api-key"))
	require.Empty(t, got.Get("Authorization"))
}

// A template that names the session cannot fill it when the caller has none:
// substituting an empty string would erase the routing id the adapter already
// set, and a gateway that requires the header reads that as missing.
func TestSessionTemplateKeepsAdapterHeaderWhenSessionUnknown(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://example.com/v1/responses", nil)
	req.Header.Set("x-opencode-session", "heron-fallback")
	applyProfileHeaders(req, types.ModelProfile{
		Headers: map[string]string{"x-opencode-session": "{{session_id}}"},
	}, "key", "model", "")

	require.Equal(t, "heron-fallback", req.Header.Get("x-opencode-session"),
		"an unresolved session placeholder keeps the adapter's routing id")
}

// Templates carry what the whole provider needs; a profile adds or overrides its
// own, key by key.
func TestProviderTemplateHeadersMerge(t *testing.T) {
	profiles, err := ApplyProviderTemplates(
		[]types.ModelProfile{{
			Name: "a", ProviderRef: "p",
			Headers: map[string]string{"X-Title": "profile", "X-Extra": "1"},
		}},
		[]types.ProviderTemplate{{
			Name: "p",
			Headers: map[string]string{"X-Title": "template", "HTTP-Referer": "https://example.com"},
		}},
	)
	require.NoError(t, err)
	require.Equal(t, "profile", profiles[0].Headers["X-Title"], "the profile wins")
	require.Equal(t, "https://example.com", profiles[0].Headers["HTTP-Referer"])
	require.Equal(t, "1", profiles[0].Headers["X-Extra"])
}
