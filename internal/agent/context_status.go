package agent

import (
	"fmt"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// contextStatusLead is how far below the compaction threshold the hint starts.
// The engine already compacts on its own at ContextConfig.CompactionThreshold;
// warning the model earlier than that is what makes it shorten the task, so
// the hint only appears in the rounds immediately before compaction.
const contextStatusLead = 0.05

// contextStatusMessage renders the per-request <context-status> hint, or nil
// while compaction is still ahead: a conversation that is merely long has
// nothing to do about it, and a block that rides every request spends attention
// on the common case. The threshold is the one the engine compacts at, so the
// warning cannot drift from the event it announces.
//
// The message is attached to one request, not added to the conversation: the
// ratio it reports changes on every round, and a stale status in the history
// would be read as the current one.
func contextStatusMessage(ratio, compactionThreshold float64) *types.Message {
	if compactionThreshold <= 0 || ratio < compactionThreshold-contextStatusLead {
		return nil
	}
	return &types.Message{
		Role: "system",
		Content: fmt.Sprintf(`<context-status>
usage_ratio: %.2f (estimated share of the input window this request uses)
The engine compacts this conversation automatically at %.2f of the window: it does so on its own, and there is no tool to call. Compaction is routine and the work carries on after it, so do not stop or shorten the task because of it.`,
			ratio, compactionThreshold),
	}
}
