package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A declared tool is withheld only when the runtime's permissions refuse it:
// private knowledge does not cost an agent Bash, neither in the advertised
// schema nor in the policy decision.
func TestBashStaysAvailableForAgentWithKnowledge(t *testing.T) {
	loop, _ := scriptTestLoop(types.PermissionsConfig{})
	agent := types.AgentConfig{
		Name:  "holder",
		Tools: types.ToolConfig{Builtin: []string{"Bash", "Read"}},
	}

	withheld, err := loop.withheldTools(context.Background(), agent, types.AgentRequest{})
	require.NoError(t, err)
	require.NotContains(t, withheld, "Bash")

	decision, reason, err := loop.toolDecision(context.Background(), agent, types.AgentRequest{},
		types.ToolCall{Name: "Bash", Arguments: map[string]any{"command": "ls"}})
	require.NoError(t, err)
	require.Equal(t, ToolAllow, decision, reason)
}
