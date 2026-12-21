package app

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/mcp"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const mcpBackgroundPollInterval = 100 * time.Millisecond

// mcpBackgroundRunner adapts the shared durable task executor to the MCP
// adapter's background hook. A call that outlives its yield window becomes a
// tool task in the same store Team and Spawn use: it keeps running after the
// tool call returned, and the model collects the result later by handle.
func mcpBackgroundRunner(runner *agent.AsyncToolExecutor) mcp.BackgroundFunc {
	if runner == nil {
		return nil
	}
	var seq atomic.Uint64
	return func(ctx context.Context, name string, args map[string]any, yield time.Duration) (*types.ToolResult, string, error) {
		now := time.Now().UTC()
		id := fmt.Sprintf("mcp-%d-%d", now.UnixNano(), seq.Add(1))
		task := types.ToolTask{
			ID:         id,
			ToolCallID: "mcp-background",
			ToolName:   name,
			Arguments:  mcp.WithDirectExecution(args),
			Status:     types.ToolTaskQueued,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		// The task outlives this tool call: the executor runs it on its own
		// context, and the caller's per-call context ends as soon as Execute
		// returns.
		if err := runner.Start(context.Background(), task); err != nil {
			return nil, "", err
		}
		if yield <= 0 {
			yield = mcp.DefaultYieldTimeout
		}
		deadline := time.NewTimer(yield)
		defer deadline.Stop()
		ticker := time.NewTicker(mcpBackgroundPollInterval)
		defer ticker.Stop()
		for {
			if latest, err := runner.Load(context.Background(), id); err == nil && latest != nil && mcpTaskTerminal(latest.Status) {
				return mcpTaskResult(latest), id, nil
			}
			select {
			case <-deadline.C:
				if latest, err := runner.Load(context.Background(), id); err == nil && latest != nil && mcpTaskTerminal(latest.Status) {
					return mcpTaskResult(latest), id, nil
				}
				return nil, id, nil
			case <-ctx.Done():
				// The turn ended before the yield window: the task keeps running
				// in the durable store and the receipt carries its handle.
				return nil, id, nil
			case <-ticker.C:
			}
		}
	}
}

func mcpTaskTerminal(status types.ToolTaskStatus) bool {
	return status == types.ToolTaskCompleted ||
		status == types.ToolTaskFailed ||
		status == types.ToolTaskCancelled
}

func mcpTaskResult(task *types.ToolTask) *types.ToolResult {
	if task.Status == types.ToolTaskCompleted {
		if task.Result != nil {
			return task.Result
		}
		return &types.ToolResult{Success: true}
	}
	message := task.Error
	if message == "" {
		message = fmt.Sprintf("MCP background task %s ended as %s", task.ID, task.Status)
	}
	return &types.ToolResult{Success: false, Error: message}
}
