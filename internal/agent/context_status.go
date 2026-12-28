package agent

import (
	"fmt"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// contextStatusMessage renders the per-request <context-status> hint, or nil
// below the compaction threshold: a conversation under that line has nothing
// for the model to act on, and warning it earlier only makes the model shorten
// the task while the engine was going to compact on its own. The threshold is
// the one the engine compacts at, so the hint cannot drift from the event it
// announces.
//
// The message is attached to one request, not added to the conversation: the
// ratio it reports changes on every round, and a stale status in the history
// would be read as the current one.
func contextStatusMessage(ratio, compactionThreshold float64) *types.Message {
	if compactionThreshold <= 0 || ratio < compactionThreshold {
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
// nil when there is nothing new to say: usage is below the compaction
// threshold, or the hint for this cycle has already gone out. The cycle resets
// when usage falls back below the threshold, which is what compaction does.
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
	if ratio < threshold {
		m.contextStatusAdvised = false
		return nil
	}
	if m.contextStatusAdvised {
		return nil
	}
	m.contextStatusAdvised = true
	return contextStatusMessage(ratio, threshold)
}
