package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCacheHitRateClampsTo100AndDistinguishesUnreported(t *testing.T) {
	// Reported zero-hit is 0% and reported.
	rate, reported := TokenUsage{PromptTokens: 1000, CacheReported: true}.CacheHitRate()
	assert.True(t, reported)
	assert.InDelta(t, 0.0, rate, 0.0001)

	// Unreported is "unknown", not 0%.
	_, reported = TokenUsage{PromptTokens: 1000}.CacheHitRate()
	assert.False(t, reported)

	// A gateway that over-reports (hit > prompt) clamps at 100.
	rate, reported = TokenUsage{PromptTokens: 100, CacheReadInputTokens: 150, CacheReported: true}.CacheHitRate()
	assert.True(t, reported)
	assert.Equal(t, 100.0, rate)

	// Legacy record without the flag but with cache counters counts as reported.
	rate, reported = TokenUsage{PromptTokens: 200, CacheReadInputTokens: 50}.CacheHitRate()
	assert.True(t, reported)
	assert.InDelta(t, 25.0, rate, 0.0001)
}

func TestTokenUsageAccumulateCacheReportedIsAnd(t *testing.T) {
	var total TokenUsage
	total.Accumulate(TokenUsage{PromptTokens: 10, CacheReported: true})
	total.Accumulate(TokenUsage{PromptTokens: 20, CacheReported: false})
	assert.False(t, total.CacheReported, "AND across contributors: one unreported makes the aggregate unreported")

	var allReported TokenUsage
	allReported.Accumulate(TokenUsage{PromptTokens: 10, CacheReported: true})
	allReported.Accumulate(TokenUsage{PromptTokens: 20, CacheReported: true})
	assert.True(t, allReported.CacheReported)

	// An empty accumulator adopts the first contributor's flag.
	var first TokenUsage
	first.Accumulate(TokenUsage{PromptTokens: 5, CacheReported: true})
	assert.True(t, first.CacheReported)

	// Empty contributors do not clear the flag.
	total.Accumulate(TokenUsage{})
	assert.False(t, total.CacheReported)
}
