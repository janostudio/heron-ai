package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsageFromAnyCacheReported(t *testing.T) {
	t.Run("explicit flag true", func(t *testing.T) {
		usage := usageFromAny(map[string]any{"cache_reported": true, "prompt_tokens": float64(10)})
		require.True(t, usage.CacheReported)
	})

	t.Run("explicit flag false with a cache counter stays reported", func(t *testing.T) {
		usage := usageFromAny(map[string]any{"cache_reported": false, "prompt_cache_hit_tokens": float64(5)})
		require.True(t, usage.CacheReported)
	})

	t.Run("no flag and no cache counters is unreported", func(t *testing.T) {
		usage := usageFromAny(map[string]any{"prompt_tokens": float64(10)})
		require.False(t, usage.CacheReported)
	})

	t.Run("snake_case counters report the cache", func(t *testing.T) {
		usage := usageFromAny(map[string]any{"cache_read_input_tokens": float64(3)})
		require.True(t, usage.CacheReported)
		usage = usageFromAny(map[string]any{"cache_creation_input_tokens": float64(2)})
		require.True(t, usage.CacheReported)
	})

	t.Run("camelCase keys report the cache too", func(t *testing.T) {
		usage := usageFromAny(map[string]any{"CacheReported": true})
		require.True(t, usage.CacheReported)

		usage = usageFromAny(map[string]any{"PromptCacheHitTokens": float64(4)})
		require.True(t, usage.CacheReported)
		require.Equal(t, 4, usage.PromptCacheHitTokens)

		usage = usageFromAny(map[string]any{"CacheReadInputTokens": float64(3)})
		require.True(t, usage.CacheReported)
		require.Equal(t, 3, usage.CacheReadInputTokens)

		usage = usageFromAny(map[string]any{"CacheCreationInputTokens": float64(2)})
		require.True(t, usage.CacheReported)
		require.Equal(t, 2, usage.CacheCreationInputTokens)
	})
}
