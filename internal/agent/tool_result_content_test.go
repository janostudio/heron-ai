package agent

import (
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A result carrying PendingInput has expressed its request in a structured
// channel already. Flattening Metadata into the text as well gives the model the
// same payload twice, and the copy it can paste into a reply is the one the user
// reads instead of the question.
func TestToolResultContentSkipsMetadataForPendingInput(t *testing.T) {
	metadata := map[string]any{"question": "which repo?", "options": []string{"a", "b"}}

	withPending := toolResultContent(&types.ToolResult{
		Success:      true,
		Content:      "question sent to the user",
		Metadata:     metadata,
		PendingInput: &types.AgentPendingInput{Question: "which repo?"},
	})
	if strings.Contains(withPending, "Metadata:") || strings.Contains(withPending, "which repo?") {
		t.Fatalf("content = %q, want no metadata copy", withPending)
	}
	if withPending != "question sent to the user" {
		t.Fatalf("content = %q, want only the confirmation", withPending)
	}

	// Without PendingInput the metadata is still the model's only view of the
	// structured facts, so it must keep travelling.
	plain := toolResultContent(&types.ToolResult{
		Success:  true,
		Content:  "3 matches",
		Metadata: map[string]any{"matches": 3},
	})
	if !strings.Contains(plain, "Metadata:") || !strings.Contains(plain, `"matches":3`) {
		t.Fatalf("content = %q, want metadata appended", plain)
	}
}

func TestToolResultContentFallsBackToError(t *testing.T) {
	if got := toolResultContent(&types.ToolResult{Error: "boom"}); got != "boom" {
		t.Fatalf("content = %q, want the error text", got)
	}
	if got := toolResultContent(&types.ToolResult{Success: true}); got != "" {
		t.Fatalf("content = %q, want empty", got)
	}
}
