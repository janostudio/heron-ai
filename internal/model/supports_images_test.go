package model

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestProviderRouterSupportsImages(t *testing.T) {
	yes := true
	no := false
	router, err := NewProviderRouter("with-images", []types.ModelProfile{
		{ID: "with-images", Name: "with-images", Protocol: "openai_chat", BaseURL: "http://127.0.0.1", SupportsImages: &yes},
		{ID: "text-only", Name: "text-only", Protocol: "openai_chat", BaseURL: "http://127.0.0.1", SupportsImages: &no},
		{ID: "unspecified", Name: "unspecified", Protocol: "openai_chat", BaseURL: "http://127.0.0.1"},
	})
	require.NoError(t, err)

	require.True(t, router.SupportsImages(types.ModelConfig{Model: "with-images"}))
	require.False(t, router.SupportsImages(types.ModelConfig{Model: "text-only"}))
	require.True(t, router.SupportsImages(types.ModelConfig{Model: "unspecified"}))
	require.True(t, router.SupportsImages(types.ModelConfig{}), "an empty model name resolves to the default model")
	require.True(t, router.SupportsImages(types.ModelConfig{Model: "unknown"}),
		"an unknown model keeps the request converter default")
}
