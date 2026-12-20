package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestTeamOutcomeResultMarksDispatchedReceipt(t *testing.T) {
	dispatched := teamOutcomeResult("dev-lead", types.TeamCallOutcome{
		Status: "dispatched", Reply: "已派 analyze 取证",
	})
	require.Contains(t, dispatched.Content, "已派 analyze 取证")
	require.Contains(t, dispatched.Content, "dispatched:")
	require.Equal(t, "dispatched", dispatched.Metadata["status"])

	done := teamOutcomeResult("dev-lead", types.TeamCallOutcome{Status: "done", Reply: "最终结论"})
	require.NotContains(t, done.Content, "dispatched:")
}
