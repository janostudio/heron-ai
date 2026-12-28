package team

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestPendingWaitsNamesTheOpenDependency(t *testing.T) {
	state := newRunState(map[string]types.Call{
		"slow": {ID: "slow"},
		"down": {ID: "down", DependsOn: []string{"slow"}},
	}, map[string]bool{})

	waits := pendingWaits(state, map[string]bool{"slow": true})
	require.Contains(t, waits, "down")
	assert.Equal(t, "dependency", waits["down"].Reason)
	assert.Equal(t, []string{"slow"}, waits["down"].BlockedBy)
	assert.NotContains(t, waits, "slow", "a running call is not waiting for anything")

	state.complete("slow")
	waits = pendingWaits(state, map[string]bool{})
	assert.NotContains(t, waits, "down", "a ready call with a free slot has no wait reason")
}

func TestPendingWaitsNamesTheCallsHoldingSlots(t *testing.T) {
	state := newRunState(map[string]types.Call{
		"next": {ID: "next"},
	}, map[string]bool{})

	waits := pendingWaits(state, map[string]bool{"b": true, "a": true})
	require.Contains(t, waits, "next")
	assert.Equal(t, "parallel_slots", waits["next"].Reason)
	assert.Equal(t, []string{"a", "b"}, waits["next"].BlockedBy)
}
