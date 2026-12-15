package eval

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestFactIndexCountsToolFailureClasses(t *testing.T) {
	header := types.EventHeader{Type: types.EventToolCallFailed, CallTurnID: "ct_1"}
	index := newFactIndex([]storage.SessionEvent{
		{EventHeader: header, Payload: map[string]any{"error_class": "permission_policy"}},
		{EventHeader: header, Payload: map[string]any{"error_class": "invalid_input"}},
		{EventHeader: header, Payload: map[string]any{}},
	})
	require.Equal(t, 3, index.toolFailures["ct_1"])
	require.Equal(t, map[string]int{
		"permission_policy": 1,
		"invalid_input":     1,
		"unknown":           1,
	}, index.toolFailureClasses["ct_1"])
}
