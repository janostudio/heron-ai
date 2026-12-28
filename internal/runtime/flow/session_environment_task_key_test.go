package flow

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An isolated Team instance is keyed by its task_key, but before this block
// named it the agent could only learn that key by guessing or inventing one
// when dispatching children.
func TestSessionEnvironmentTextNamesIsolatedTaskKey(t *testing.T) {
	text := sessionEnvironmentText("fs_demo", "fs_demo:dev-lead:2", "repoA-143")
	require.Contains(t, text, "- task_key: repoA-143")
	require.Contains(t, sessionEnvironmentText("fs_demo", "fs_demo:frontdesk", ""), "team_session_id: fs_demo:frontdesk")
	require.NotContains(t, sessionEnvironmentText("fs_demo", "fs_demo:frontdesk", ""), "task_key:")
}
