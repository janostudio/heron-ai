package call

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A record whose text quotes a placeholder must come through as text. Models
// do this: a reply citing the configuration it just read contains the very
// template somebody is substituting it into, and re-expanding it referenced a
// record the call never took — failing an unrelated call.
func TestRecordTemplatesDoNotExpandRecordText(t *testing.T) {
	records := []types.SharedRecord{{
		RecordID: "r1",
		Name:     "Self",
		Status:   types.RecordActive,
		Revision: 1,
		Summary:  "config now reads ${records.ChangeSet.Data.reply}",
	}}

	got, err := expandRecordTemplates("query: ${records.Self}", records)
	require.NoError(t, err)
	require.Equal(t, "query: config now reads ${records.ChangeSet.Data.reply}", got)
}

// Two records that quote each other stay literal: expansion walks the template,
// never the text it inserts.
func TestRecordTemplatesDoNotFollowRecordQuotes(t *testing.T) {
	records := []types.SharedRecord{
		{RecordID: "r1", Name: "A", Status: types.RecordActive, Revision: 1, Summary: "${records.B}"},
		{RecordID: "r2", Name: "B", Status: types.RecordActive, Revision: 1, Summary: "${records.A}"},
	}

	got, err := expandRecordTemplates("${records.A}", records)
	require.NoError(t, err)
	require.Equal(t, "${records.B}", got)
}

// Every placeholder the template itself carries still resolves, and an unknown
// one is still an error.
func TestRecordTemplatesExpandTemplatePlaceholders(t *testing.T) {
	records := []types.SharedRecord{
		{RecordID: "r1", Name: "Report", Status: types.RecordActive, Revision: 1, Summary: "all green"},
		{RecordID: "r2", Name: "Task", Status: types.RecordActive, Revision: 1, Summary: "zip"},
	}

	got, err := expandRecordTemplates("result: ${records.Report} / ${records.Task}", records)
	require.NoError(t, err)
	require.Equal(t, "result: all green / zip", got)

	_, err = expandRecordTemplates("result: ${records.Missing}", records)
	require.Error(t, err)
	require.Contains(t, err.Error(), `record "Missing" not found among call inputs`)
}
