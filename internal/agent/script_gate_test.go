package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/tool/script"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A batch without Script must not gain a gate: the gate costs a closure and a
// context value per turn, and more importantly its presence is how the runtime
// knows the sandbox is in play.
func TestScriptGateOnlyWhenScriptIsCalled(t *testing.T) {
	loop := &TurnLoop{}
	ctx := loop.withScriptGate(context.Background(), types.AgentConfig{}, types.AgentRequest{}, 1,
		[]types.ToolCall{{Name: "Read"}, {Name: "Bash"}})
	_, ok := script.GateFromContext(ctx)
	assert.False(t, ok)
}

func TestScriptGateIsPublishedWhenScriptIsCalled(t *testing.T) {
	loop := &TurnLoop{}
	ctx := loop.withScriptGate(context.Background(), types.AgentConfig{}, types.AgentRequest{}, 1,
		[]types.ToolCall{{Name: script.ToolName}})
	gate, ok := script.GateFromContext(ctx)
	require.True(t, ok)
	require.NotNil(t, gate)
}

// Nesting has to be refused before the gate delegates: an inner Script would get
// its own step budget and replay log, so the outer step count would stop
// describing the work done.
func TestScriptGateRefusesNestedScript(t *testing.T) {
	loop := &TurnLoop{}
	ctx := loop.withScriptGate(context.Background(), types.AgentConfig{}, types.AgentRequest{}, 1,
		[]types.ToolCall{{Name: script.ToolName}})
	gate, ok := script.GateFromContext(ctx)
	require.True(t, ok)

	result, err := gate(ctx, script.ToolName, map[string]any{"code": "return 1;"})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Contains(t, result.Error, "cannot call itself")
}

// A reader nests inner calls under their REPL call by matching the inner
// `script_call_id` against the outer `script_id`; both halves have to be the
// same id, and the outer one only exists if this tagging runs.
func TestScriptEventsCarryTheSameScriptIDOnBothSides(t *testing.T) {
	code := "const r = tools.Bash({command: \"ls\"}); return r.content;"
	outer := tagScriptEvent(context.Background(), map[string]any{
		"tool_name": script.ToolName,
		"arguments": map[string]any{"code": code},
	})
	id, _ := outer["script_id"].(string)
	require.NotEmpty(t, id)

	inner := tagScriptEvent(script.WithStep(context.Background(), id, 0), map[string]any{
		"tool_name": "Bash",
	})
	assert.Equal(t, id, inner["script_call_id"])
	assert.Equal(t, 0, inner["script_step"])
}

// The completion of an outer call carries the result, not the program text, so
// there is nothing to derive an id from and none is invented.
func TestScriptEventWithoutCodeGetsNoScriptID(t *testing.T) {
	payload := tagScriptEvent(context.Background(), map[string]any{
		"tool_name": script.ToolName,
		"content":   "done",
	})
	assert.NotContains(t, payload, "script_id")
}
