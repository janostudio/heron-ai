package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestDefaultToolPolicyRequiresApprovalForDangerousBash(t *testing.T) {
	policy := NewDefaultToolPolicy()
	decision, reason, err := policy.Check(context.Background(), ToolPolicyRequest{
		Agent: types.AgentConfig{HITL: &types.HITLConfig{Enabled: true}},
		Call: types.ToolCall{
			Name:      "Bash",
			Arguments: map[string]any{"command": "rm -rf project/tmp"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, ToolRequireApproval, decision)
	// The reason names the command, so the operator knows which word triggered the
	// question instead of guessing which of several rules applied.
	require.Contains(t, reason, "rm -rf")
}

func TestDefaultContextPolicyNormalizesBlocks(t *testing.T) {
	policy := NewDefaultContextPolicy()
	blocks := policy.Build(types.AgentRequest{
		ContextBlocks: []types.ContextBlock{
			{Kind: "input", Source: "user", Text: "first", Priority: 1},
			{Kind: "input", Source: "user", Text: "duplicate", Priority: 2},
			{Kind: "knowledge", Source: "kb", Text: "guide", Priority: 3},
		},
	})
	require.Len(t, blocks, 2)
	require.Equal(t, "knowledge", blocks[0].Kind)
	require.Equal(t, "input", blocks[1].Kind)
}

type approvalToolExecutor struct {
	executed int
}

func (e *approvalToolExecutor) Execute(_ context.Context, _ string, _ map[string]any) (*types.ToolResult, error) {
	e.executed++
	return &types.ToolResult{Success: true, Content: "approved execution"}, nil
}

func (e *approvalToolExecutor) NeedsApproval(string, map[string]any) (bool, error) {
	return true, nil
}

func TestTurnLoopToolApprovalCreatesDurableWaitingCheckpointAndResumes(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{ToolCalls: []types.ToolCall{{
				ID: "danger-1", Name: "Bash",
				Arguments: map[string]any{"command": "echo protected"},
			}}},
			{Text: "completed"},
		},
	}
	executor := &approvalToolExecutor{}
	checkpoints := &memoryCheckpointStore{}
	loop := NewTurnLoop(
		model, executor, nil, NewRouteParser(), NewHITLGate(0),
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{
			{Role: "system", Content: "stable"},
			{Role: "user", Content: "run"},
		}},
	)
	loop.SetCheckpointStore(checkpoints)

	agentConfig := types.AgentConfig{
		Name:  "approval-agent",
		Model: types.ModelConfig{Model: "test"},
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		HITL:  &types.HITLConfig{Enabled: true},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}
	first, err := loop.Run(context.Background(), agentConfig, types.AgentRequest{
		AgentID: "approval-agent", AgentTurnID: "turn-approval",
	})
	require.NoError(t, err)
	require.Equal(t, types.TurnWaitingApproval, first.Status)
	require.NotNil(t, first.PendingApproval)
	require.NotNil(t, first.Checkpoint)
	require.Equal(t, 0, executor.executed)

	resumed, err := loop.Run(context.Background(), agentConfig, types.AgentRequest{
		AgentID:            "approval-agent",
		AgentTurnID:        "turn-approval",
		ResumeCheckpointID: first.Checkpoint.ID,
		ResumeApprovalID:   first.PendingApproval.RequestID,
		ResumeApproval: &types.HITLResponse{
			RequestID: first.PendingApproval.RequestID,
			Approved:  true,
		},
	})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, resumed.Status)
	require.Equal(t, 1, executor.executed)
	require.Equal(t, "completed", resumed.Reply)
}

func TestTurnLoopToolApprovalDeniedDoesNotExecute(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{{
			ToolCalls: []types.ToolCall{{
				ID: "danger-denied", Name: "Bash",
				Arguments: map[string]any{"command": "echo protected"},
			}},
		}},
	}
	executor := &approvalToolExecutor{}
	checkpoints := &memoryCheckpointStore{}
	loop := NewTurnLoop(
		model, executor, nil, NewRouteParser(), NewHITLGate(0),
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "run"}}},
	)
	loop.SetCheckpointStore(checkpoints)

	first, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "approval-denied",
		Model: types.ModelConfig{Model: "test"},
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		HITL:  &types.HITLConfig{Enabled: true},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}, types.AgentRequest{AgentID: "approval-denied", AgentTurnID: "turn-denied"})
	require.NoError(t, err)
	require.Equal(t, types.TurnWaitingApproval, first.Status)

	resumed, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "approval-denied",
		Model: types.ModelConfig{Model: "test"},
		Tools: types.ToolConfig{Builtin: []string{"Bash"}},
		HITL:  &types.HITLConfig{Enabled: true},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}, types.AgentRequest{
		AgentID:            "approval-denied",
		AgentTurnID:        "turn-denied",
		ResumeCheckpointID: first.Checkpoint.ID,
		ResumeApprovalID:   first.PendingApproval.RequestID,
		ResumeApproval: &types.HITLResponse{
			RequestID: first.PendingApproval.RequestID,
			Approved:  false,
			Reason:    "operator rejected",
		},
	})
	require.NoError(t, err)
	// A refusal is a decision that succeeded, not a broken turn: the loop
	// continues so the model can react to it (ask, re-plan, explain), and the
	// reason lands in the conversation rather than ending it. What must not
	// change is the effect: nothing ran.
	require.NotEqual(t, types.TurnFailed, resumed.Status)
	require.Equal(t, 0, executor.executed)
	require.NotEmpty(t, model.lastMessages)
	joined := ""
	for _, message := range model.lastMessages {
		joined += message.Content + "\n"
	}
	require.Contains(t, joined, "approval denied")
}

func TestTurnLoopCheckpointCompatibilityRejectsFutureVersion(t *testing.T) {
	checkpoints := &memoryCheckpointStore{}
	checkpoints.items = map[string]types.AgentCheckpoint{
		"future": {
			ID:      "future",
			Version: types.CurrentAgentCheckpointVersion + 1,
			Status:  types.TurnWaitingInput,
		},
	}
	loop := NewTurnLoop(
		&mockModelProvider{}, &mockToolExecutor{}, nil, NewRouteParser(), nil,
		NewHookExecutor(), &mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "resume"}}},
	)
	loop.SetCheckpointStore(checkpoints)
	_, err := loop.Run(context.Background(), types.AgentConfig{
		Name: "future-checkpoint", Model: types.ModelConfig{Model: "test"},
	}, types.AgentRequest{
		AgentID: "future-checkpoint", ResumeCheckpointID: "future",
	})
	require.ErrorContains(t, err, "unsupported version")
}

func TestTurnLoopRetriesTransientModelError(t *testing.T) {
	model := &mockModelProvider{
		err:       errors.New("temporary service unavailable"),
		responses: []types.ChatResponse{{Text: "recovered"}},
	}
	loop := NewTurnLoop(
		model, &mockToolExecutor{}, nil, NewRouteParser(), nil,
		NewHookExecutor(), &mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "retry"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Loop: types.LoopConfig{MaxRounds: 1, MaxModelRetries: 1},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, "recovered", result.Reply)
	require.Equal(t, 2, model.attempts)
	require.Len(t, result.Requests, 2)
}

func TestTurnLoopCompletionPolicyRequiresToolEvidence(t *testing.T) {
	loop := NewTurnLoop(
		&mockModelProvider{responses: []types.ChatResponse{{Text: "done"}}},
		&mockToolExecutor{}, nil, NewRouteParser(), nil, NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "task"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Loop:       types.LoopConfig{MaxRounds: 1},
		Completion: types.CompletionConfig{RequireTool: true},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "Tool call is required")
}

func TestTurnLoopStuckDetectionStopsRepeatedToolCalls(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{ToolCalls: []types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]any{"file": "a"}}}},
			{ToolCalls: []types.ToolCall{{ID: "r2", Name: "Read", Arguments: map[string]any{"file": "a"}}}},
		},
	}
	loop := NewTurnLoop(
		model, &mockToolExecutor{}, nil, NewRouteParser(), nil, NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "task"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop: types.LoopConfig{
			MaxRounds: 3,
			Stuck: types.StuckConfig{
				MaxSameToolCalls: 2,
				Action:           "fail",
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "stuck")
}

func TestIsContextLimitErrorDoesNotClassifyUnrelatedError(t *testing.T) {
	require.False(t, isContextLimitError(errors.New("network unavailable")))
}

// 内置安全底线不能被配置清空；外部配置只能追加。
func TestToolPolicyMergesDefaultsWithConfig(t *testing.T) {
	policy := NewPermissionPolicy(types.PermissionsConfig{}, []string{"kubectl delete ns", " RM -RF ", ""}, types.ToolApprovalFloor{})

	if decision, _, _ := policy.Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "git reset --hard HEAD"}},
	}); decision != ToolRequireApproval {
		t.Fatalf("built-in phrase must still apply, got %s", decision)
	}
	if decision, _, _ := policy.Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "kubectl delete ns prod"}},
	}); decision != ToolRequireApproval {
		t.Fatalf("configured phrase must apply, got %s", decision)
	}
	if decision, _, _ := policy.Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "go test ./..."}},
	}); decision != ToolAllow {
		t.Fatalf("ordinary command must pass, got %s", decision)
	}
}

func TestDefaultToolPolicyIgnoresEmptyConfig(t *testing.T) {
	policy := NewPermissionPolicy(types.PermissionsConfig{}, nil, types.ToolApprovalFloor{})
	if decision, _, _ := policy.Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "sudo reboot"}},
	}); decision != ToolRequireApproval {
		t.Fatalf("empty config must not disable defaults, got %s", decision)
	}
}

// A system-placed dynamic block is a legitimate shape: it states something that
// only holds for this turn. It is kept honest by ordering (the renderer puts it
// below every stable block), not by rejection.
func TestValidateContextBlocksAcceptsKnownAnnotations(t *testing.T) {
	require.NoError(t, ValidateContextBlocks([]types.ContextBlock{
		{Kind: "rules", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilityStable},
		{Kind: "responsibility", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilitySemiStable},
		{Kind: "wakeup_facts", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilityDynamic},
		{Kind: "input", Placement: types.ContextPlacementUser, Stability: types.ContextStabilityDynamic, Compressible: true},
	}))
}

func TestValidateContextBlocksRejectsUnknownStability(t *testing.T) {
	err := ValidateContextBlocks([]types.ContextBlock{
		{Kind: "rules", Placement: types.ContextPlacementSystem, Stability: "stabel"},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown stability")
}

func TestValidateContextBlocksRejectsUnknownPlacement(t *testing.T) {
	err := ValidateContextBlocks([]types.ContextBlock{
		{Kind: "rules", Placement: "sys", Stability: types.ContextStabilityStable},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown placement")
}

// System messages sit above the compaction boundary, so a compressible flag on
// one promises an exemption that is already unconditional.
func TestValidateContextBlocksRejectsCompressibleSystemBlock(t *testing.T) {
	err := ValidateContextBlocks([]types.ContextBlock{
		{
			Kind: "responsibility", Placement: types.ContextPlacementSystem,
			Stability: types.ContextStabilitySemiStable, Compressible: true,
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "system-placed and compressible")
}

func floorOf(bash, envFileWrite *bool) types.ToolApprovalFloor {
	return types.ToolApprovalFloor{Bash: bash, EnvFileWrite: envFileWrite}
}

func boolRef(v bool) *bool { return &v }

// tools.approval_floor 是内置底线的显式开关：键缺失（nil）= 与引入这个配置项之前
// 逐字一致；显式 false 只关掉对应的那条底线，不放松 posture，也不能吞掉
// restricted_bash_phrases 追加的短语。
func TestPermissionPolicyApprovalFloor(t *testing.T) {
	cases := []struct {
		name    string
		posture types.PermissionsConfig
		phrases []string
		floor   types.ToolApprovalFloor
		tool    string
		args    map[string]any
		want    ToolDecision
	}{
		{
			name:    "keys absent keeps the bash floor",
			posture: types.PermissionsConfig{Bash: types.PermissionAllow},
			floor:   types.ToolApprovalFloor{},
			tool:    "Bash",
			args:    map[string]any{"command": "rm -rf tmp/"},
			want:    ToolRequireApproval,
		},
		{
			name:    "keys absent keeps the env file floor",
			posture: types.PermissionsConfig{Write: types.PermissionAllow},
			floor:   types.ToolApprovalFloor{},
			tool:    "Write",
			args:    map[string]any{"file": ".env.local"},
			want:    ToolRequireApproval,
		},
		{
			name:    "bash=false lets rm -rf follow the posture",
			posture: types.PermissionsConfig{Bash: types.PermissionAllow},
			floor:   floorOf(boolRef(false), nil),
			tool:    "Bash",
			args:    map[string]any{"command": "rm -rf tmp/"},
			want:    ToolAllow,
		},
		{
			name:    "bash=false keeps restricted_bash_phrases",
			posture: types.PermissionsConfig{Bash: types.PermissionAllow},
			phrases: []string{"terraform destroy"},
			floor:   floorOf(boolRef(false), nil),
			tool:    "Bash",
			args:    map[string]any{"command": "terraform destroy"},
			want:    ToolRequireApproval,
		},
		{
			name:    "bash=false does not touch the env file floor",
			posture: types.PermissionsConfig{Write: types.PermissionAllow},
			floor:   floorOf(boolRef(false), nil),
			tool:    "Write",
			args:    map[string]any{"file": ".env"},
			want:    ToolRequireApproval,
		},
		{
			name:    "env_file_write=false lets a .env write follow the posture",
			posture: types.PermissionsConfig{Write: types.PermissionAllow},
			floor:   floorOf(nil, boolRef(false)),
			tool:    "Write",
			args:    map[string]any{"file": ".env"},
			want:    ToolAllow,
		},
		{
			name:    "env_file_write=false does not touch the bash floor",
			posture: types.PermissionsConfig{Bash: types.PermissionAllow},
			floor:   floorOf(nil, boolRef(false)),
			tool:    "Bash",
			args:    map[string]any{"command": "sudo reboot"},
			want:    ToolRequireApproval,
		},
		{
			name:    "bash=false still honors a posture ask",
			posture: types.PermissionsConfig{Bash: types.PermissionAsk},
			floor:   floorOf(boolRef(false), nil),
			tool:    "Bash",
			args:    map[string]any{"command": "rm -rf tmp/"},
			want:    ToolRequireApproval,
		},
		{
			name:    "bash=false still honors a posture deny",
			posture: types.PermissionsConfig{Bash: types.PermissionDeny},
			floor:   floorOf(boolRef(false), boolRef(false)),
			tool:    "Bash",
			args:    map[string]any{"command": "rm -rf tmp/"},
			want:    ToolDeny,
		},
		{
			name:    "env_file_write=false still honors a posture deny",
			posture: types.PermissionsConfig{Write: types.PermissionDeny},
			floor:   floorOf(nil, boolRef(false)),
			tool:    "Write",
			args:    map[string]any{"file": ".env"},
			want:    ToolDeny,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := NewPermissionPolicy(tc.posture, tc.phrases, tc.floor)
			decision, _, err := policy.Check(context.Background(), ToolPolicyRequest{
				Call: types.ToolCall{Name: tc.tool, Arguments: tc.args},
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, decision)
		})
	}
}
