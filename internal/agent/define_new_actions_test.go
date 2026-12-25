package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The three new Define actions forward their spec through to the writer with
// the right request shape, and report the next-turn hint for each.
func TestDefineToolForwardsCreateSkill(t *testing.T) {
	fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
		Action: "create_skill", Mode: "created", Reloaded: true,
	}}
	tool := newDefineFixture(t, fake)

	spec := map[string]any{"name": "reviewer", "description": "reviews", "body": "be thorough"}
	result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
		"action": "create_skill",
		"spec":   spec,
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.NotNil(t, fake.skillReq)
	assert.Equal(t, definitions.ModeCreate, fake.skillReq.Mode)
	assert.Equal(t, "reviewer", fake.skillReq.Spec["name"])

	report := decodeDefineReport(t, result)
	assert.Contains(t, report.Hint, "skill")
	assert.Contains(t, report.Hint, "next turn")
}

func TestDefineToolForwardsCreateRuleWithUpsertMode(t *testing.T) {
	fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
		Action: "create_rule", Mode: "updated", Reloaded: true,
	}}
	tool := newDefineFixture(t, fake)

	result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
		"action": "create_rule",
		"mode":   "upsert",
		"spec":   map[string]any{"id": "tone", "content": "be concise"},
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.NotNil(t, fake.ruleReq)
	assert.Equal(t, definitions.ModeUpsert, fake.ruleReq.Mode)
	assert.Equal(t, "tone", fake.ruleReq.Spec["id"])

	report := decodeDefineReport(t, result)
	assert.Contains(t, report.Hint, "rule")
}

func TestDefineToolForwardsUpdateSettingsPatch(t *testing.T) {
	fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
		Action: "update_settings", Mode: "updated", Reloaded: true,
	}}
	tool := newDefineFixture(t, fake)

	patch := map[string]any{"runtime": map[string]any{"max_agent_rounds": 5}}
	result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
		"action": "update_settings",
		"spec":   patch,
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.NotNil(t, fake.settingsReq)
	assert.Equal(t, 5, fake.settingsReq.Patch["runtime"].(map[string]any)["max_agent_rounds"])

	report := decodeDefineReport(t, result)
	assert.Contains(t, report.Hint, "hot settings")
	assert.Contains(t, report.Hint, "restart")
}

func TestDefineToolRejectsModeOnUpdateSettings(t *testing.T) {
	fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
		Action: "update_settings", Mode: "updated", Reloaded: true,
	}}
	tool := newDefineFixture(t, fake)

	result, err := tool.Execute(stateToolContext("agent-a"), map[string]any{
		"action": "update_settings",
		"mode":   "create",
		"spec":   map[string]any{"runtime": map[string]any{"max_agent_rounds": 5}},
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	assert.Contains(t, result.Error, "mode is not used by update_settings")
	assert.Nil(t, fake.settingsReq)
}

// The description must tell the model which settings sections are hot and that
// the rest need a restart — otherwise it will keep trying update_settings on
// mcp/logging and get rejected.
func TestDefineToolDescriptionCoversSettingsHotness(t *testing.T) {
	tool := newDefineFixture(t, &fakeDefinitionWriter{})
	desc := tool.Description()
	for _, token := range []string{
		"create_skill", "create_rule", "update_settings",
		"runtime", "knowledge", "permissions", "agents", "tools.restricted_bash_phrases",
		"need a restart",
	} {
		assert.Contains(t, desc, token)
	}
	params := tool.Parameters()
	action := params["action"].(map[string]any)
	assert.Contains(t, action["enum"], "create_skill")
	assert.Contains(t, action["enum"], "create_rule")
	assert.Contains(t, action["enum"], "update_settings")
	specDesc := params["spec"].(map[string]any)["description"].(string)
	for _, token := range []string{"create_skill", "create_rule", "update_settings"} {
		assert.Contains(t, specDesc, token)
	}
}

// The publish event still fires for the new actions.
func TestDefineToolRecordsPublishEventForNewActions(t *testing.T) {
	fake := &fakeDefinitionWriter{result: &definitions.ApplyResult{
		Action: "update_settings", Mode: "updated", Files: []string{"/tmp/config/settings.json"}, Reloaded: true,
	}}
	tool := newDefineFixture(t, fake)
	sw := &capturingWriter{}
	tool.SetSessionWriter(sw)

	ctx := types.WithToolScope(stateToolContext("agent-a"), types.ToolScope{
		AgentID: "agent-a", FlowSessionID: "fs_test_session",
	})
	result, err := tool.Execute(ctx, map[string]any{
		"action": "update_settings",
		"spec":   map[string]any{"runtime": map[string]any{"max_agent_rounds": 5}},
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Len(t, sw.events, 1)
	assert.Equal(t, types.EventDefinitionPublished, sw.events[0].Type)
	assert.Equal(t, "update_settings", sw.events[0].Payload["action"])
	assert.Equal(t, true, sw.events[0].Payload["reloaded"])
}
