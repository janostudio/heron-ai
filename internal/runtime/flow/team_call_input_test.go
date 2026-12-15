package flow

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The callee's agent prompt has to carry the dispatch parameters: they are what
// the caller handed over with the task, and unlike a record they exist before any
// turn ends.
func TestTeamCallInputListsDispatchParams(t *testing.T) {
	got := teamCallInput("fix the login bug", map[string]string{
		"worktree_action": "acquire_branch",
		"repo":            "repo-a",
	})
	require.Contains(t, got, "fix the login bug")
	require.Contains(t, got, "## Dispatch parameters")
	require.Contains(t, got, "- repo: repo-a")
	require.Contains(t, got, "- worktree_action: acquire_branch")
	require.Equal(t, "fix the login bug", teamCallInput("fix the login bug", nil))
}
