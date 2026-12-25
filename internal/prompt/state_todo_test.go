package prompt

import (
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestHarnessReminderRendersStateTodo(t *testing.T) {
	blocks := []types.ContextBlock{{
		Kind: types.ContextBlockStateTodo, Text: "[待办清单] 你 State 里尚未完成的 next_steps（共 1 条；已完成的不显示）\n- [pending] i-1  B1 fix anchor",
		Stability: types.ContextStabilityDynamic, Placement: types.ContextPlacementUser,
	}}
	reminder := harnessReminder(blocks)
	if !strings.Contains(reminder, "[待办清单]") {
		t.Fatalf("harness reminder missing todo block: %q", reminder)
	}
	if body := (&PromptRenderer{}).BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: blocks}); strings.Contains(body, "[待办清单]") {
		t.Fatalf("todo block duplicated into trailing user prompt: %q", body)
	}
}
