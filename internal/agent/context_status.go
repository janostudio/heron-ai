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
usage_ratio: %.2f (estimated share of the input window)
Compaction is automatic at %.2f of the window and the work carries on after it; there is no tool to call. Do not stop or shorten the task because of it.`,
			ratio, compactionThreshold),
	}
}

// ContextStatusMessage returns the <context-status> hint for this request, or
// nil when there is nothing new to say: usage is below the lead window, or the
// hint for this cycle has already gone out. The cycle resets when usage falls
// back below the lead window, which is what compaction does.
func (m *MessageContextManager) ContextStatusMessage() *types.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	threshold := m.config.CompactionThreshold
	if threshold <= 0 {
		return nil
	}
	ratio := 0.0
	if m.config.MaxInputTokens > 0 {
		ratio = float64(m.estimateMessagesLocked()) / float64(m.config.MaxInputTokens)
	}
	if ratio < threshold-contextStatusLead {
		m.contextStatusAdvised = false
		return nil
	}
	if m.contextStatusAdvised {
		return nil
	}
	m.contextStatusAdvised = true
	return contextStatusMessage(ratio, threshold)
}
