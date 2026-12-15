package agent

import (
	"fmt"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Thresholds at which a request starts carrying a <context-status> hint.
// Automatic compaction fires at 0.90 of the input window by default
// (ContextConfig.CompactionThreshold); these sit below it so the model still
// has a boundary of its own to wrap up at.
const (
	contextStatusConsiderRatio   = 0.50
	contextStatusPrioritizeRatio = 0.80
)

// contextStatusMessage renders the per-request <context-status> hint, or nil
// below the first threshold: a block that appears on every request spends
// tokens and attention on the common case where there is nothing to do about it.
//
// The message is attached to one request, not added to the conversation: the
// ratio it reports changes on every round, and a stale status in the history
// would be read as the current one.
func contextStatusMessage(ratio float64) *types.Message {
	action := ""
	switch {
	case ratio >= contextStatusPrioritizeRatio:
		action = "prioritize_compaction"
	case ratio >= contextStatusConsiderRatio:
		action = "consider_compaction"
	default:
		return nil
	}
	return &types.Message{
		Role: "system",
		Content: fmt.Sprintf(`<context-status>
usage_ratio: %.2f (estimated share of the input window this request uses)
recommended_action: %s
At consider_compaction, finish the step in hand and save what the next turn needs. At prioritize_compaction, do that before starting anything new. The engine performs the compaction itself; there is no tool to call.`,
			ratio, action),
	}
}
