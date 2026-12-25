package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestConfigToolViews(t *testing.T) {
	defs := &types.Definitions{
		Flow: types.Flow{
			ID:          "flow-1",
			EntryTeamID: "desk",
			Teams: map[string]types.FlowTeamBinding{
				"desk": {ID: "desk", TeamID: "desk-team", CanActivate: []string{"work"}},
				"work": {ID: "work", TeamID: "work-team", Inputs: types.InputSpec{FlowRecords: []string{"Plan"}}},
			},
		},
		Teams: map[string]types.Team{
			"desk-team": {
				ID:     "desk-team",
				Goal:   "answer",
				Source: "workspace",
				Output: types.OutputSpec{Record: "DeskReply"},
				Calls: map[string]types.Call{
					"answer": {ID: "answer", Type: types.CallAgent, AgentID: "desk"},
				},
			},
			"work-team": {
				ID: "work-team",
				Calls: map[string]types.Call{
					"run": {
						ID: "run", Type: types.CallCommand,
						Command: &types.CommandSpec{Command: "echo hi"},
						Inputs:  types.InputSpec{FlowRecords: []string{"Plan"}, Records: []types.InputBinding{{From: "answer", Record: "Report"}}},
						Output:  types.OutputSpec{Record: "Done"},
					},
				},
			},
		},
		Agents: map[string]types.AgentConfig{
			"desk": {
				Name: "desk", Body: "body", Skills: []string{"qa"},
				Model: types.ModelConfig{Model: "mock"},
				Tools: types.ToolConfig{Builtin: []string{"Read"}},
				Loop:  types.LoopConfig{MaxRounds: 4},
				HITL:  &types.HITLConfig{Enabled: true},
			},
			"plain": {Name: "plain", Model: types.ModelConfig{Model: "mock"}},
		},
	}

	all := teamViews(defs, "")
	require.Len(t, all, 2)
	filtered := teamViews(defs, "desk")
	require.Len(t, filtered, 1)
	require.Equal(t, "desk-team", filtered[0]["team"])
	byBinding := teamViews(defs, "work")
	require.Len(t, byBinding, 1)
	require.Equal(t, "work-team", byBinding[0]["team"])
	require.True(t, matchesName("desk-team", "desk", defs, true))
	require.True(t, matchesName("desk", "desk", defs, true))
	require.False(t, matchesName("desk-team", "nope", defs, true))

	agents := agentViews(defs, "")
	require.Len(t, agents, 2)
	one := agentViews(defs, "desk")
	require.Len(t, one, 1)
	require.Equal(t, "mock", one[0]["model"])
	require.Contains(t, one[0]["skills"], "qa")
	hitlView, ok := one[0]["hitl"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, hitlView["enabled"])
	require.Equal(t, []string{}, hitlView["require"])

	model := modelView(defs)
	require.Equal(t, 2, model["agents_total"])
	require.Equal(t, 2, model["agents_naming_a_model"])
	require.Equal(t, []string{}, emptyIfNil(nil))
	require.Equal(t, []string{"a"}, emptyIfNil([]string{"a"}))
}

func TestHookExecutorBestEffort(t *testing.T) {
	hook := NewHookExecutor()
	require.Nil(t, (*HookExecutor)(nil).ExecuteBestEffort(context.Background(), HookOnStart, types.HookPayload{}))
	require.Nil(t, hook.ExecuteBestEffort(nil, HookOnStart, types.HookPayload{})) //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错

	called := 0
	hook.Register(HookOnStart, func(_ context.Context, payload types.HookPayload) error {
		called++
		require.Equal(t, HookOnStart, payload.Event)
		return nil
	})
	require.NoError(t, hook.ExecuteBestEffort(context.Background(), HookOnStart, types.HookPayload{}))
	require.Equal(t, 1, called)

	hook.Register(HookOnStart, func(context.Context, types.HookPayload) error {
		return errors.New("hook boom")
	})
	require.ErrorContains(t, hook.ExecuteBestEffort(context.Background(), HookOnStart, types.HookPayload{}), "hook boom")
}

func TestHITLGateRegisterAndSubmit(t *testing.T) {
	var nilGate *HITLGate
	require.Error(t, nilGate.Register(types.HITLRequest{RequestID: "r1"}))

	gate := NewHITLGate(0)
	require.NoError(t, gate.Register(types.HITLRequest{RequestID: "r1"}))
	require.NoError(t, gate.Register(types.HITLRequest{RequestID: "r1"}), "duplicate registration is a no-op")
	require.Equal(t, 1, gate.PendingCount())

	require.NoError(t, gate.SubmitResponse(types.HITLResponse{RequestID: "r1", Approved: true}))
	require.Equal(t, 0, gate.PendingCount())
	require.ErrorContains(t, gate.SubmitResponse(types.HITLResponse{RequestID: "missing"}), "no pending request")

	require.NoError(t, gate.Register(types.HITLRequest{RequestID: "r2"}))
	require.NoError(t, gate.SubmitResponse(types.HITLResponse{RequestID: "r2", Approved: true}))
	require.Equal(t, 0, gate.PendingCount())
}

func TestIncompatibleCheckpointAndRemoveSummary(t *testing.T) {
	err := incompatibleCheckpoint("cp-1", "tool schema")
	require.ErrorContains(t, err, "cp-1")
	require.ErrorContains(t, err, "tool schema")

	messages := []types.Message{
		{Role: "user", Content: "hello"},
		{Role: "user", Content: compactedContextMarker + "old summary"},
		{Role: "assistant", Content: "answer"},
	}
	trimmed := removeCompactionSummary(messages)
	require.Len(t, trimmed, 2)
	require.Equal(t, "hello", trimmed[0].Content)
	require.Equal(t, "answer", trimmed[1].Content)
}

func TestToolMetadataSetters(t *testing.T) {
	collect := &CollectTool{}
	require.Equal(t, "Collect", collect.Name())
	require.NotEmpty(t, collect.Description())
	require.False(t, collect.NeedsApproval())
	require.Equal(t, types.ToolSerial, collect.Execution().Class)
	require.NotEmpty(t, collect.Parameters())

	define := &DefineTool{}
	define.SetSessionWriter(nil)
	require.Equal(t, "Define", define.Name())

	loop := &TurnLoop{}
	loop.SetToolPolicy(nil)
	loop.SetContextPolicy(nil)
	require.Nil(t, loop.currentToolPolicy())
	require.Nil(t, loop.contextPolicy)

	for _, tool := range []interface {
		Name() string
		Description() string
		NeedsApproval() bool
		Execution() types.ToolExecutionSpec
		Parameters() map[string]any
	}{
		NewKnowledgeTool(nil),
		NewLogsTool(nil),
		NewConfigTool(nil),
		NewRecordTool(nil),
	} {
		require.NotEmpty(t, tool.Name())
		require.NotEmpty(t, tool.Description())
		require.False(t, tool.NeedsApproval())
		require.NotEmpty(t, tool.Parameters())
	}
}
