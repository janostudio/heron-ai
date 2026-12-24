package call

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordSummaryUsesReplyFieldFromJSON(t *testing.T) {
	raw := `{"status":"done","reply":"修复通过：12/12 单测","findings":["a","b"]}`
	require.Equal(t, "修复通过：12/12 单测", recordSummary(raw))
}

func TestRecordSummaryCapsLongTextToOneLine(t *testing.T) {
	raw := "第一行\n" + strings.Repeat("很长的结论", 80)
	summary := recordSummary(raw)
	require.NotContains(t, summary, "\n")
	require.LessOrEqual(t, len([]rune(summary)), recordSummaryLimit+1)
	require.True(t, strings.HasSuffix(summary, "…"))
}

func TestRecordSummaryKeepsShortText(t *testing.T) {
	require.Equal(t, "raw text", recordSummary("  raw text "))
}
