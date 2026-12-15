package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestToolFailureEventFieldsCarriesClass(t *testing.T) {
	fields := toolFailureEventFields(&types.ToolResult{
		Success:    false,
		Error:      "command exited with code 1",
		ErrorClass: types.ToolErrorCommandFailed,
	}, "fallback")
	require.Equal(t, "command exited with code 1", fields["error"])
	require.Equal(t, string(types.ToolErrorCommandFailed), fields["error_class"])
	require.NotContains(t, fields, "retryable")
}

func TestToolFailureEventFieldsClassifiesWithoutResult(t *testing.T) {
	fields := toolFailureEventFields(nil, "parameter file is required")
	require.Equal(t, string(types.ToolErrorInvalidInput), fields["error_class"])
}

func TestToolFailureEventFieldsMarksRetryable(t *testing.T) {
	fields := toolFailureEventFields(&types.ToolResult{
		Success:    false,
		Error:      "connection refused",
		ErrorClass: types.ToolErrorTransient,
		Retryable:  true,
	}, "fallback")
	require.Equal(t, true, fields["retryable"])
}

func TestFailureStreakHelpers(t *testing.T) {
	streaks := map[string]int{
		"Bash\x00command_failed": 2,
		"Grep\x00invalid_input":  1,
	}
	resetFailureStreaks(streaks, "Bash")
	require.NotContains(t, streaks, "Bash\x00command_failed")
	require.Contains(t, streaks, "Grep\x00invalid_input")
	require.Equal(t, 1, maxFailureStreak(streaks))
	require.Equal(t, types.DefaultMaxSameFailureClass, sameFailureCap(types.StuckConfig{}))
}

func TestStuckReasonSameFailureClass(t *testing.T) {
	stuck := types.StuckConfig{}.WithDefaults()
	reason := stuckReason(stuck, 0, 0, 0, 0, 3)
	require.Contains(t, reason, "same error class")
}

func TestLoopStateSnapshotPersistsFailureState(t *testing.T) {
	streaks := map[string]int{"Bash\x00command_failed": 2}
	softened := map[string]bool{"Bash\x00command_failed": true}
	snapshot := loopStateSnapshot("", 0, 0, 0, map[string]bool{}, map[string]bool{}, streaks, softened)
	require.Equal(t, 2, snapshot.FailureStreaks["Bash\x00command_failed"])
	require.True(t, snapshot.SoftenedFailures["Bash\x00command_failed"])

	streaks["Bash\x00command_failed"] = 9
	softened["Bash\x00command_failed"] = false
	require.Equal(t, 2, snapshot.FailureStreaks["Bash\x00command_failed"], "snapshot must copy the map")
	require.True(t, snapshot.SoftenedFailures["Bash\x00command_failed"], "snapshot must copy the map")
}
