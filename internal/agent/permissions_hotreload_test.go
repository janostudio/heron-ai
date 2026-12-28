package agent

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// SetPermissions replaces the policy safely while turns are running
// (go test -race). A reload landing mid-turn must not race the policy reads.
func TestTurnLoopSetPermissionsConcurrentWithDecisionIsRaceFree(t *testing.T) {
	loop := NewTurnLoop(nil, nil, nil, nil, nil, nil, nil)
	ctx := context.Background()
	agent := types.AgentConfig{Name: "a", Tools: types.ToolConfig{Builtin: []string{"Bash"}}}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			loop.SetPermissions(types.PermissionsConfig{Bash: types.PermissionAsk}, []string{"curl | sh"})
			loop.SetPermissions(types.PermissionsConfig{Bash: types.PermissionAllow}, nil)
		}
	}()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_, _, err := loop.toolDecision(ctx, agent, types.AgentRequest{}, types.ToolCall{Name: "Bash"})
				require.NoError(t, err)
				_ = loop.deniedTools()
				_ = loop.scriptBindableTools(agent)
			}
		}()
	}
	close(stop)
	wg.Wait()
}

// A turn pins the policy it started with: a permissions reload during the turn
// does not change the decision for calls of that turn, and the next turn sees
// the new policy.
func TestTurnLoopPinsToolPolicyPerTurn(t *testing.T) {
	loop := NewTurnLoop(nil, nil, nil, nil, nil, nil, nil)
	loop.SetToolPolicy(NewDefaultToolPolicy())

	pinned := withToolPolicy(context.Background(), loop.currentToolPolicy())
	require.Equal(t, ToolAllow, mustDecision(t, loop, pinned, "Bash"))

	loop.SetPermissions(types.PermissionsConfig{Bash: types.PermissionDeny}, nil)

	// The turn that pinned the old policy keeps its decision.
	require.Equal(t, ToolAllow, mustDecision(t, loop, pinned, "Bash"))
	// A new turn (no pinned policy) gets the new one.
	require.Equal(t, ToolDeny, mustDecision(t, loop, context.Background(), "Bash"))
}

func mustDecision(t *testing.T, loop *TurnLoop, ctx context.Context, tool string) ToolDecision {
	t.Helper()
	decision, _, err := loop.toolDecision(ctx, types.AgentConfig{Name: "a"}, types.AgentRequest{}, types.ToolCall{Name: tool})
	require.NoError(t, err)
	return decision
}

// The restricted bash phrases from settings are merged into the policy built by
// SetPermissions; a reload's phrase list is honored on the next build.
func TestSetPermissionsHonorsRestrictedPhrases(t *testing.T) {
	loop := NewTurnLoop(nil, nil, nil, nil, nil, nil, nil)
	loop.SetPermissions(types.PermissionsConfig{}, []string{"terraform destroy"})
	decision, reason, err := loop.toolPolicyFor(context.Background()).Check(context.Background(), ToolPolicyRequest{
		Agent: types.AgentConfig{Name: "a"},
		Call:  types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "terraform destroy"}},
	})
	require.NoError(t, err)
	require.Equal(t, ToolRequireApproval, decision)
	require.Contains(t, reason, "terraform destroy")
}

// permission_mode 是冷配置：启动时由 WithPermissions 设定，之后的热重载
// SetPermissions 只更新 posture 与受限短语，不能改变 mode，也不能把 bypass 丢掉。
func TestSetPermissionsPreservesPermissionMode(t *testing.T) {
	loop := NewTurnLoop(nil, nil, nil, nil, nil, nil, nil)
	loop.WithPermissions(types.PermissionsConfig{Bash: types.PermissionAllow}, nil, types.PermissionModeBypass)

	loop.SetPermissions(types.PermissionsConfig{Bash: types.PermissionAllow}, []string{"terraform destroy"})
	decision, _, err := loop.toolPolicyFor(context.Background()).Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "rm -rf tmp/"}},
	})
	require.NoError(t, err)
	require.Equal(t, ToolAllow, decision, "startup bypass mode must survive SetPermissions")

	decision, _, err = loop.toolPolicyFor(context.Background()).Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "terraform destroy"}},
	})
	require.NoError(t, err)
	require.Equal(t, ToolAllow, decision, "bypass mode skips configured phrases too")

	floored := NewTurnLoop(nil, nil, nil, nil, nil, nil, nil)
	floored.WithPermissions(types.PermissionsConfig{Bash: types.PermissionAllow}, nil, types.PermissionModeDefault)
	floored.SetPermissions(types.PermissionsConfig{Bash: types.PermissionAllow}, []string{"terraform destroy"})
	decision, _, err = floored.toolPolicyFor(context.Background()).Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "rm -rf tmp/"}},
	})
	require.NoError(t, err)
	require.Equal(t, ToolRequireApproval, decision, "default mode keeps the built-in floor after SetPermissions")

	decision, _, err = floored.toolPolicyFor(context.Background()).Check(context.Background(), ToolPolicyRequest{
		Call: types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "terraform destroy"}},
	})
	require.NoError(t, err)
	require.Equal(t, ToolRequireApproval, decision, "configured phrases still apply in default mode")
}
