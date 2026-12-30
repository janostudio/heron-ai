package prompt

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRecordsTextAppendsRecordReferenceLine(t *testing.T) {
	records := []types.SharedRecord{{
		RecordID: "r-1",
		Name:     "AnalysisReport",
		Kind:     "analysis",
		Revision: 3,
		Summary:  "根因是缺锁",
		Data:     map[string]any{"root_cause": "missing lock"},
		Basis:    []types.BasisRef{{Path: "internal/a.go", Lines: []int{12}}},
	}}

	text := recordsText(records)
	require.Contains(t, text, "根因是缺锁")
	require.Contains(t, text, "root_cause='missing lock'")
	require.Contains(t, text, "basis=internal/a.go:12")
	require.True(t, strings.HasSuffix(text, "record=AnalysisReport rev 3 — 全文可用 Record(name=\"AnalysisReport\") 取"),
		"the reference line is appended after the existing lines, got: %q", text)
}

func TestRecordsTextReferenceLineWithoutName(t *testing.T) {
	records := []types.SharedRecord{{
		Kind:     "analysis",
		Revision: 2,
		Summary:  "无名字的 record",
	}}

	text := recordsText(records)
	require.Contains(t, text, "record=analysis rev 2")
	require.NotContains(t, text, "Record(name=\"\")", "an empty name must not be rendered as a callable reference")
}

func TestRecordsTextNoReferenceWhenNameAndKindBothEmpty(t *testing.T) {
	records := []types.SharedRecord{{Summary: "既无名也无 kind"}}

	text := recordsText(records)
	require.Equal(t, "既无名也无 kind", text)
}
