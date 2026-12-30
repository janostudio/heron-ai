package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/definitions"
)

func TestDefineToolForwardsDeleteActions(t *testing.T) {
	cases := []struct {
		action string
		spec   map[string]any
		kind   string
		name   string
		agent  string
	}{
		{action: "delete_agent", spec: map[string]any{"name": "reviewer"}, kind: definitions.DeleteKindAgent, name: "reviewer"},
		{action: "delete_team", spec: map[string]any{"id": "qa_team"}, kind: definitions.DeleteKindTeam, name: "qa_team"},
		{action: "delete_cron", spec: map[string]any{"id": "nightly"}, kind: definitions.DeleteKindCron, name: "nightly"},
		{action: "delete_skill", spec: map[string]any{"name": "reviewer"}, kind: definitions.DeleteKindSkill, name: "reviewer"},
		{action: "delete_rule", spec: map[string]any{"id": "tone", "agent": "assistant"}, kind: definitions.DeleteKindRule, name: "tone", agent: "assistant"},
		{action: "unbind_team", spec: map[string]any{"id": "qa"}, kind: definitions.DeleteKindFlowBinding, name: "qa"},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
				Action:   tc.action,
				Mode:     "deleted",
				Deleted:  []string{"agents/x/AGENT.md"},
				Cascaded: []string{"team:qa_team"},
				Reloaded: true,
			}}
			tool := newDefineFixture(t, fake)

			result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
				"action": tc.action,
				"spec":   tc.spec,
			})
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.NotNil(t, fake.deleteReq)
			assert.Equal(t, tc.kind, fake.deleteReq.Kind)
			assert.Equal(t, tc.name, fake.deleteReq.Name)
			assert.Equal(t, tc.agent, fake.deleteReq.Agent)
			assert.Zero(t, fake.calls-1, "one delete call reaches the writer")

			report := decodeDefineReport(t, result)
			assert.Equal(t, "next_turn", report.Effective)
			assert.Contains(t, report.Hint, "next turn")
			assert.Contains(t, report.Hint, "cleaned up")
			assert.Equal(t, []string{"agents/x/AGENT.md"}, result.Metadata["deleted"])
			assert.Equal(t, []string{"team:qa_team"}, result.Metadata["cascaded"])
		})
	}
}

func TestDefineToolRejectsModeOnDeleteActions(t *testing.T) {
	for _, action := range []string{
		"delete_agent", "delete_team", "delete_cron", "delete_skill", "delete_rule", "unbind_team",
	} {
		t.Run(action, func(t *testing.T) {
			fake := &fakeDefinitionWriter{}
			tool := newDefineFixture(t, fake)

			result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
				"action": action,
				"mode":   "create",
				"spec":   map[string]any{"name": "reviewer"},
			})
			require.NoError(t, err)
			require.False(t, result.Success)
			assert.Contains(t, result.Error, "mode is not used by "+action)
			assert.Nil(t, fake.deleteReq)
		})
	}
}

func TestDefineToolDeleteRequiresName(t *testing.T) {
	fake := &fakeDefinitionWriter{}
	tool := newDefineFixture(t, fake)

	result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
		"action": "delete_agent",
		"spec":   map[string]any{},
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	assert.Contains(t, result.Error, "spec.name is required")
	assert.Nil(t, fake.deleteReq)
}
