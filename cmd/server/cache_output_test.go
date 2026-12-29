package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestWritePromptResultCacheLineDistinguishesUnreported(t *testing.T) {
	resultFor := func(usage types.TokenUsage) types.FlowTurnResult {
		return types.FlowTurnResult{
			Session:     types.FlowSession{ID: "fs-1", Status: types.SessionIdle},
			Reply:       "done",
			TeamResults: []types.TeamTurnResult{{Usage: usage}},
		}
	}

	// Unreported counters print a dash instead of a misleading 0.0%.
	var unreported bytes.Buffer
	require.NoError(t, writePromptResult(&unreported, "f", "m", resultFor(types.TokenUsage{
		PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110,
	})))
	require.Contains(t, unreported.String(), "Cache: —\n")
	require.NotContains(t, unreported.String(), "(0.0%)")

	// Reported zero-hit prints 0.0%.
	var zeroHit bytes.Buffer
	require.NoError(t, writePromptResult(&zeroHit, "f", "m", resultFor(types.TokenUsage{
		PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, CacheReported: true,
	})))
	require.Contains(t, zeroHit.String(), "Cache: 0 of 100 prompt tokens (0.0%)\n")

	// Reported hit uses PromptTokens as denominator and one formula.
	var hit bytes.Buffer
	require.NoError(t, writePromptResult(&hit, "f", "m", resultFor(types.TokenUsage{
		PromptTokens: 200, CompletionTokens: 10, TotalTokens: 210, CacheReadInputTokens: 50, CacheReported: true,
	})))
	require.Contains(t, hit.String(), "Cache: 50 of 200 prompt tokens (25.0%)\n")
}
