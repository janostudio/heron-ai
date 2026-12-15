package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// budgetTracker counts model rounds, tool calls and volume. It deliberately has
// no wall clock: an agent's cost is how much work it does, not how long the
// clock runs, and a time-based stop cannot tell "still working" from "wedged".
type budgetTracker struct {
	limit types.AgentBudget
	usage types.AgentBudgetUsage
}

func newBudgetTracker(limit types.AgentBudget, now time.Time) (*budgetTracker, error) {
	return &budgetTracker{
		limit: limit,
		usage: types.AgentBudgetUsage{StartedAt: now.UTC()},
	}, nil
}

func (b *budgetTracker) checkContext(ctx context.Context) error {
	return contextErr(ctx)
}

func (b *budgetTracker) beforeModel(ctx context.Context) error {
	return b.checkContext(ctx)
}

func (b *budgetTracker) addTool(count, output, fileChanges int) {
	b.usage.ToolCalls += count
	b.usage.ToolOutput += output
	b.usage.FileChanges += fileChanges
}

func (b *budgetTracker) checkUsage() error {
	if b.limit.MaxInputTokens > 0 && b.usage.InputTokens > b.limit.MaxInputTokens {
		return fmt.Errorf("agent budget exceeded: max_input_tokens=%d", b.limit.MaxInputTokens)
	}
	if b.limit.MaxOutputTokens > 0 && b.usage.OutputTokens > b.limit.MaxOutputTokens {
		return fmt.Errorf("agent budget exceeded: max_output_tokens=%d", b.limit.MaxOutputTokens)
	}
	if b.limit.MaxFileChanges > 0 && b.usage.FileChanges > b.limit.MaxFileChanges {
		return fmt.Errorf("agent budget exceeded: max_file_changes=%d", b.limit.MaxFileChanges)
	}
	if b.limit.MaxToolOutput > 0 && b.usage.ToolOutput > b.limit.MaxToolOutput {
		return fmt.Errorf("agent budget exceeded: max_tool_output=%d", b.limit.MaxToolOutput)
	}
	return nil
}

func (b *budgetTracker) usageSnapshot() types.AgentBudgetUsage {
	return b.usage
}
