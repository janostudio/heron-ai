package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A command call renders records into the environment, so a missing one fails
// it; an agent call only reads one input less. The distinction decides which
// dispatch waits for a record its caller has not published yet.
func TestCommandCallReadsRecord(t *testing.T) {
	team := Team{Calls: map[string]Call{
		"work": {Type: CallAgent, Inputs: InputSpec{FlowRecords: []string{"OwnerReply"}}},
		"slot": {Type: CallCommand, Inputs: InputSpec{
			FlowRecords: []string{"WorktreeState"},
			TeamRecords: []string{"OwnerReply"},
		}},
	}}

	require.True(t, team.CommandCallReadsRecord("WorktreeState"))
	require.False(t, team.CommandCallReadsRecord("OwnerReply"),
		"an agent call reading the record does not make a command call fail")
	require.False(t, team.CommandCallReadsRecord(""))
}
