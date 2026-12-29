package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The evidence log is walked through its byte-range index: listing records must
// not load the whole evidence.jsonl.
func TestEvidenceListAllReadsByRangeNotWholeFile(t *testing.T) {
	ctx := context.Background()
	inner := NewFileStore(t.TempDir())
	recording := newRecordingStore(inner)
	store := NewJSONLEvidenceStore(recording)
	const sessionID = "fs_evidence_range"
	for i := 0; i < 4; i++ {
		require.NoError(t, store.Publish(ctx, sessionID, types.SharedRecord{
			RecordID: "r" + string(rune('a'+i)), Kind: "note", Name: "n", Scope: types.RecordScopeFlow,
			Summary: "s", Revision: i + 1, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}))
	}
	path := ".agents/data/sessions/" + sessionID + "/evidence.jsonl"
	recording2 := newRecordingStore(inner)
	reader := NewJSONLEvidenceStore(recording2)
	records, err := reader.List(ctx, sessionID, "")
	require.NoError(t, err)
	require.Len(t, records, 4)
	require.Equal(t, 0, recording2.readFor[path], "the whole evidence log must not be read")
	require.Positive(t, recording2.calls["ReadRange"], "the records come from ReadRange")
}
