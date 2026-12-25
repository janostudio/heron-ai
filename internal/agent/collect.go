package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// CollectTool implements the builtin Collect tool (design 20 §2.1, decision
// D10). It blocks until the spawned children referenced by handles (returned
// by an asynchronous Spawn, wait=false + deliver=parent) reach a terminal
// state, then returns their results aligned with the handles. Handles that
// already finished return immediately. A failed child is reported as a
// per-handle error entry, not as a failure of the Collect call itself.
//
// Durability: the referenced tasks live in the durable tool task store, so a
// Collect in a later parent turn (or after a process restart) still resolves
// them. Children interrupted by a restart are failed by AsyncToolExecutor
// recovery and surface as per-handle errors here.
type CollectTool struct {
	runner *AsyncToolExecutor
}

// NewCollectTool creates the Collect tool on top of the shared async tool
// executor (task store + subscriptions).
func NewCollectTool(runner *AsyncToolExecutor) *CollectTool {
	return &CollectTool{runner: runner}
}

func (t *CollectTool) Name() string { return "Collect" }

func (t *CollectTool) Description() string {
	return "Collect results of spawned children from asynchronous Spawn calls (wait=false, deliver=parent) " +
		"and of long-running MCP tool calls that returned a task handle. " +
		"Team calls run in the background too, but their results are delivered automatically as a tool result: do not call Collect to wait for a Team. " +
		"Pending entries are returned instead of blocking when handles are still running; wait_ms bounds how long to wait (default 5s, max 30s). Failed children are reported per handle."
}

func (t *CollectTool) NeedsApproval() bool { return false }

func (t *CollectTool) Execution() types.ToolExecutionSpec {
	// Collect blocks until children finish; it must not run in parallel with
	// other tool calls of the same round.
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

const (
	defaultCollectWait = 5 * time.Second
	maxCollectWait     = 30 * time.Second
)

func (t *CollectTool) Parameters() map[string]any {
	return map[string]any{
		"handles": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Handles (task ids) returned by asynchronous Spawn calls",
		},
		"wait_ms": map[string]any{
			"type":        "integer",
			"description": "How long to wait for still-running handles, in milliseconds (default 5000, max 30000). Use 0 to return pending entries immediately. Team handles never wait: their results arrive automatically.",
		},
	}
}

func (t *CollectTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.runner == nil || t.runner.TaskStore() == nil {
		return collectError("Collect tool is not configured"), nil
	}
	raw, ok := params["handles"]
	if !ok {
		return collectError("Collect requires handles from an asynchronous Spawn"), nil
	}
	list, ok := raw.([]any)
	if !ok {
		return collectError("Collect handles must be an array of task ids"), nil
	}
	if len(list) == 0 {
		return collectError("Collect handles must not be empty"), nil
	}
	handles := make([]string, 0, len(list))
	for i, entry := range list {
		switch value := entry.(type) {
		case string:
			handles = append(handles, value)
		case map[string]any:
			id, _ := value["task_id"].(string)
			if id == "" {
				return collectError(fmt.Sprintf("Collect handle %d is missing task_id", i)), nil
			}
			handles = append(handles, id)
		default:
			return collectError(fmt.Sprintf("Collect handle %d must be a task id string or an object with task_id", i)), nil
		}
	}
	wait := collectWaitFromParams(params)
	deadline := time.Now().Add(wait)

	entries := make([]map[string]any, len(handles))
	resolved := 0
	pending := 0
	interrupted := ""
	var collectedMedia []types.MediaAttachment
	addTaskMedia := func(task *types.ToolTask) {
		if task != nil && task.Result != nil && len(task.Result.Media) > 0 {
			collectedMedia = append(collectedMedia, task.Result.Media...)
		}
	}
	for i, handle := range handles {
		task, err := t.runner.Load(ctx, handle)
		if err != nil {
			entries[i] = map[string]any{"handle": handle, "error": err.Error()}
			if ctx.Err() != nil {
				interrupted = ctx.Err().Error()
			}
			continue
		}
		if task == nil {
			entries[i] = map[string]any{"handle": handle, "error": "task not found"}
			continue
		}
		if task.ToolName == TeamRunToolName {
			// A running Team result is delivered by the runtime's completion
			// callback as a tool result; waiting here would duplicate it and
			// block the caller's turn for minutes. A finished Team task is read
			// back from the durable store like any other task so a caller can
			// re-read a result after compaction.
			if !toolTaskTerminal(task.Status) {
				entries[i] = teamPendingEntry(handle, task)
				pending++
				continue
			}
			resolved++
			entries[i] = collectEntry(handle, task)
			addTaskMedia(task)
			continue
		}
		if toolTaskTerminal(task.Status) {
			resolved++
			entries[i] = collectEntry(handle, task)
			addTaskMedia(task)
			continue
		}
		remaining := time.Until(deadline)
		if remaining > 0 {
			waited, waitErr := t.waitTerminalBounded(ctx, handle, remaining)
			if waitErr != nil {
				entries[i] = map[string]any{"handle": handle, "error": waitErr.Error()}
				if ctx.Err() != nil {
					interrupted = ctx.Err().Error()
				}
				continue
			}
			task = waited
			if toolTaskTerminal(task.Status) {
				resolved++
				entries[i] = collectEntry(handle, task)
				addTaskMedia(task)
				continue
			}
		}
		entries[i] = pendingChildEntry(handle, task)
		pending++
	}
	content, _ := json.Marshal(entries)
	errorsCount := len(handles) - resolved - pending
	completed := resolved + pending
	result := &types.ToolResult{
		Success: errorsCount == 0,
		Content: string(content),
		Media:   collectedMedia,
		Metadata: map[string]any{
			"handles":  len(handles),
			"resolved": resolved,
			"pending":  pending > 0,
		},
	}
	if completed < len(handles) {
		result.Error = fmt.Sprintf("%d of %d handles could not be resolved", len(handles)-completed, len(handles))
		if interrupted != "" {
			result.Error += ": " + interrupted
		}
	}
	return result, nil
}

func collectWaitFromParams(params map[string]any) time.Duration {
	wait := defaultCollectWait
	if raw, ok := params["wait_ms"]; ok {
		var ms int64
		switch value := raw.(type) {
		case int:
			ms = int64(value)
		case int64:
			ms = value
		case float64:
			ms = int64(value)
		}
		if ms < 0 {
			ms = 0
		}
		wait = time.Duration(ms) * time.Millisecond
	}
	if wait > maxCollectWait {
		wait = maxCollectWait
	}
	return wait
}

func teamPendingEntry(handle string, task *types.ToolTask) map[string]any {
	return map[string]any{
		"handle":  handle,
		"task_id": task.ID,
		"status":  string(task.Status),
		"pending": true,
		"note":    "this team is managed by the runtime; its result is delivered automatically as a tool result — end the turn and wait for it instead of calling Collect",
	}
}

func pendingChildEntry(handle string, task *types.ToolTask) map[string]any {
	return map[string]any{
		"handle":  handle,
		"task_id": task.ID,
		"status":  string(task.Status),
		"pending": true,
		"note":    "child is still running; call Collect again later with wait_ms to wait, or continue other work",
	}
}

// waitTerminalBounded waits at most wait for the task to finish. It returns
// the latest task snapshot when the wait expires without a terminal status.
func (t *CollectTool) waitTerminalBounded(ctx context.Context, id string, wait time.Duration) (*types.ToolTask, error) {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	task, err := t.waitTerminal(waitCtx, id)
	if err == nil {
		return task, nil
	}
	if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	latest, loadErr := t.runner.Load(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	return latest, nil
}

// waitTerminal returns the task once it reaches a terminal status. It first
// checks the durable store, then subscribes to live updates; a subscription
// that closes without a terminal state (dropped slow subscriber) re-checks
// the store instead of busy-looping on a fresh subscription.
func (t *CollectTool) waitTerminal(ctx context.Context, id string) (*types.ToolTask, error) {
	for {
		task, err := t.runner.Load(ctx, id)
		if err != nil {
			return nil, err
		}
		if toolTaskTerminal(task.Status) {
			return task, nil
		}
		updates, err := t.runner.Subscribe(ctx, id)
		if err != nil {
			return nil, err
		}
		for update := range updates {
			if toolTaskTerminal(update.Status) {
				task = &update
				return task, nil
			}
		}
		// Channel closed without a terminal update: context cancelled or the
		// subscriber was dropped. Re-check the durable task.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func collectEntry(handle string, task *types.ToolTask) map[string]any {
	entry := map[string]any{
		"handle":  handle,
		"task_id": task.ID,
		"status":  string(task.Status),
	}
	if key, ok := task.Arguments["key"].(string); ok && key != "" {
		entry["key"] = key
	}
	if task.Result != nil {
		var payload map[string]any
		if json.Unmarshal([]byte(task.Result.Content), &payload) == nil {
			// Merge the child outcome (reply / error); the task-level status
			// and the task's own key remain authoritative.
			for field, value := range payload {
				if field == "status" || field == "key" {
					continue
				}
				entry[field] = value
			}
		} else if task.Result.Content != "" {
			entry["reply"] = task.Result.Content
		}
	}
	if task.Status != types.ToolTaskCompleted && task.Error != "" {
		entry["error"] = task.Error
	}
	if task.ToolName == TeamRunToolName && task.Acknowledged {
		// A Team result the caller already consumed belongs to an earlier turn.
		// Models re-read old handles as if they were current progress; marking
		// the entry stale keeps a history lookup from being mistaken for news.
		entry["stale"] = true
		entry["note"] = "该 Team 结果已在更早的回合回报并收尾；这里只用于回溯，不代表当前进展——当前进展以本轮提醒与最新记录为准"
	}
	return entry
}

func toolTaskTerminal(status types.ToolTaskStatus) bool {
	return status == types.ToolTaskCompleted ||
		status == types.ToolTaskFailed ||
		status == types.ToolTaskCancelled
}

func collectError(message string) *types.ToolResult {
	return &types.ToolResult{Success: false, Error: message, Content: message}
}
