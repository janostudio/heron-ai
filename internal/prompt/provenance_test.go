package prompt

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The inline record copy is flattened and truncated, so it has to point at the
// tool call that returns the full body.
func TestRecordsTextPointsAtFullRecordBody(t *testing.T) {
	text := recordsText([]types.SharedRecord{{
		Name:     "AnalysisReport",
		Revision: 3,
		Summary:  "根因在前端",
		Data:     map[string]any{"hypotheses": []any{"a", "b", "c", "d", "e", "f"}},
	}})
	require.Contains(t, text, "根因在前端")
	require.Contains(t, text, `record=AnalysisReport rev=3`)
	require.Contains(t, text, `Record(record="AnalysisReport")`)
}
