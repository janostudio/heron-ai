package flow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The flow-level event repeats records the team layer already wrote. The copy it
// carries must lose the basis — the input snapshot — while the live result keeps
// it, because that result is what the record is published from.
func TestTrimTeamResultBodiesDropsBasisFromCopyOnly(t *testing.T) {
	record := types.SharedRecord{
		RecordID: "rec_1",
		Name:     "Findings",
		Basis:    []types.BasisRef{{Path: "notes.md", Revision: "sha256:aaa"}},
	}
	result := types.TeamTurnResult{
		Records: []types.SharedRecord{record},
		CallResults: map[string]types.CallResult{
			"work": {CallTurnID: "tt_test_turn:work", Records: []types.SharedRecord{record}},
		},
	}

	trimmed := trimTeamResultBodies(result)

	require.Len(t, trimmed.Records, 1)
	assert.Empty(t, trimmed.Records[0].Basis, "the flow-level copy must not carry the basis")
	assert.Equal(t, "rec_1", trimmed.Records[0].RecordID)
	assert.Empty(t, trimmed.CallResults["work"].Records[0].Basis)

	assert.Len(t, result.Records[0].Basis, 1, "the caller's result keeps its basis")
	assert.Len(t, result.CallResults["work"].Records[0].Basis, 1)
}
