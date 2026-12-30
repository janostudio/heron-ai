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

// The record names travel in Metadata as well as the footer: the durable
// result callback reads them from there to settle the caller's todo items.
func TestTeamOutcomeResultCarriesRecordNamesInMetadata(t *testing.T) {
	result := teamOutcomeResult("check", types.TeamCallOutcome{
		Status:  "done",
		Reply:   "验收通过",
		Records: []string{"TestDecision", "AcceptanceReport"},
	})
	require.Contains(t, result.Content, "(records: TestDecision, AcceptanceReport)")
	got, ok := result.Metadata["records"].([]string)
	require.True(t, ok, "records must be a []string in Metadata")
	require.Equal(t, []string{"TestDecision", "AcceptanceReport"}, got)

	empty := teamOutcomeResult("check", types.TeamCallOutcome{Status: "done", Reply: "没有 record"})
	require.NotContains(t, empty.Metadata, "records", "no records means no metadata key")
}
