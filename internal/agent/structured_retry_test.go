package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The corrective turn has to say which keys the schema requires: a model that
// answered in prose once repeats the same shape, and the retry is the last
// chance to steer it.
func TestStructuredRetryInstructionNamesRequiredKeys(t *testing.T) {
	schema := &types.StructuredOutput{
		Type: "json_schema",
		Schema: map[string]any{
			"reply":   map[string]any{"type": "string", "required": true},
			"intent":  map[string]any{"type": "string", "required": true},
			"pending": map[string]any{"type": "array"},
		},
	}

	message := structuredRetryInstruction(schema)
	require.Contains(t, message, "intent, reply")
	require.NotContains(t, message, "pending")
	require.Contains(t, message, "reply field", "重写时要把上一轮已写给用户的内容带进 reply")

	require.Contains(t, structuredRetryInstruction(nil), "Return one complete JSON object only")
	require.Contains(t, structuredRetryInstruction(nil), "reply field")
}
