package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAIUsageCacheReportedTracksPresence(t *testing.T) {
	var absent openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105}}`), &absent))
	out := convertOpenAIResponse(absent)
	assert.False(t, out.Usage.CacheReported, "absent cache counters must not look like a reported 0% hit rate")
	_, reported := out.Usage.CacheHitRate()
	assert.False(t, reported)

	var present openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60}}`), &present))
	out = convertOpenAIResponse(present)
	assert.True(t, out.Usage.CacheReported)
	rate, reported := out.Usage.CacheHitRate()
	assert.True(t, reported)
	assert.InDelta(t, 40.0, rate, 0.0001)

	var detailsOnly openAIResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":0}}}`), &detailsOnly))
	out = convertOpenAIResponse(detailsOnly)
	assert.True(t, out.Usage.CacheReported, "a present prompt_tokens_details object reports cached_tokens, even when zero")
}

func TestResponsesUsageCacheReportedTracksPresence(t *testing.T) {
	var absent responsesUsage
	require.NoError(t, json.Unmarshal([]byte(`{"input_tokens":12,"output_tokens":3}`), &absent))
	usage := absent.tokenUsage()
	assert.False(t, usage.CacheReported)

	var present responsesUsage
	require.NoError(t, json.Unmarshal([]byte(`{"input_tokens":12,"output_tokens":3,"input_tokens_details":{"cached_tokens":8}}`), &present))
	usage = present.tokenUsage()
	assert.True(t, usage.CacheReported)
	assert.Equal(t, 8, usage.PromptCacheHitTokens)
}
