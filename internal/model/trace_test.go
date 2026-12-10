package model

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func traceContext(sessionID, agentID, teamID string) context.Context {
	return types.WithToolScope(context.Background(), types.ToolScope{
		FlowSessionID: sessionID,
		AgentID:       agentID,
		TeamID:        teamID,
	})
}

// A timeout line has to say which session and agent it belongs to; otherwise the
// only question a reader has — which turn — stays open.
func TestWithTraceAddsCorrelationFields(t *testing.T) {
	fields := withTrace(traceContext("fs_test_session", "reviewer", "review"), map[string]any{
		"model": "stub",
		"error": "timeout",
	})

	require.Equal(t, "fs_test_session", fields["flow_session_id"])
	require.Equal(t, "reviewer", fields["agent_id"])
	require.Equal(t, "review", fields["team_id"])
	require.Equal(t, "stub", fields["model"])
	require.Equal(t, "timeout", fields["error"])
}

// A call outside an agent turn (startup probes, catalog discovery) has no scope;
// the line must still be written, just without the fields.
func TestWithTraceWithoutScopeLeavesFieldsAlone(t *testing.T) {
	fields := withTrace(context.Background(), map[string]any{"model": "stub"})

	require.Equal(t, map[string]any{"model": "stub"}, fields)
}

// An empty scope means "nobody could be named", not "everybody": absent fields are
// how that is expressed.
func TestWithTraceOmitsEmptyScopeFields(t *testing.T) {
	fields := withTrace(traceContext("", "reviewer", ""), map[string]any{"model": "stub"})

	require.Equal(t, "reviewer", fields["agent_id"])
	require.NotContains(t, fields, "flow_session_id")
	require.NotContains(t, fields, "team_id")
}

// The call's own fields are the more specific statement about what failed.
func TestWithTraceKeepsCallFieldsOnClash(t *testing.T) {
	fields := withTrace(traceContext("fs_test_session", "reviewer", "review"), map[string]any{
		"agent_id": "resolved-at-call-site",
	})

	require.Equal(t, "resolved-at-call-site", fields["agent_id"])
}
