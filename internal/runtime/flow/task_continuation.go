package flow

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	continuableTasksLimit      = 8
	continuableGoalRunes       = 80
	continuableConclusionRunes = 80
)

// ContinuableTasks renders the isolated tasks callerSessionID dispatched in
// this session, newest first. Finished and closed tasks stay listed: the same
// task_key reopens its instance, and this block keeps that key visible after
// the task ledger drops the task on summary.
func (r *Runtime) ContinuableTasks(ctx context.Context, sessionID, callerSessionID string) string {
	if r == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(callerSessionID) == "" {
		return ""
	}
	tree, err := r.loadTaskTree(ctx, sessionID)
	if err != nil {
		return ""
	}
	latest := make(map[string]*TaskNode)
	for _, node := range tree.Nodes {
		if node.TaskKey == "" || node.DispatchedBy != callerSessionID {
			continue
		}
		if current, ok := latest[node.TaskKey]; !ok || node.EventSeq > current.EventSeq {
			latest[node.TaskKey] = node
		}
	}
	if len(latest) == 0 {
		return ""
	}
	nodes := make([]*TaskNode, 0, len(latest))
	for _, node := range latest {
		nodes = append(nodes, node)
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].EventSeq != nodes[j].EventSeq {
			return nodes[i].EventSeq > nodes[j].EventSeq
		}
		return nodes[i].TaskKey < nodes[j].TaskKey
	})
	var b strings.Builder
	b.WriteString("[可续任务] 你派出过的任务（续问用 Team(..., continue_of=<task_key>) 回到同一实例，已关闭的会重开；新任务照常传新的 task_key）")
	for index, node := range nodes {
		if index >= continuableTasksLimit {
			fmt.Fprintf(&b, "\n- 另有 %d 条未列出", len(nodes)-continuableTasksLimit)
			break
		}
		fmt.Fprintf(&b, "\n- %s  %s  「%s」  task_key=%s", node.TeamID, continuableTaskState(node),
			truncateLedgerText(firstLine(node.Goal), continuableGoalRunes), node.TaskKey)
		if node.Conclusion != "" {
			fmt.Fprintf(&b, "  结果：%s", truncateLedgerText(firstLine(node.Conclusion), continuableConclusionRunes))
		}
	}
	return b.String()
}

// continuableTaskState names the state in the caller's terms: whether the
// task's instance is still open or closed and reopenable.
func continuableTaskState(node *TaskNode) string {
	if node.Closed {
		return "closed(可重开)"
	}
	switch node.Status {
	case types.SessionRunning, types.SessionCreated:
		return "running"
	case types.SessionCompleted, types.SessionIdle:
		return "done"
	case types.SessionFailed:
		return "failed"
	case types.SessionCancelled:
		return "cancelled"
	default:
		return string(node.Status)
	}
}

// ResolveTaskContinuation turns continue_of into the task_key of an existing
// isolated task owned by the calling instance. "last" picks the most recently
// active task of the target Team; any other value must name an existing
// task_key of that Team. The resolution is by recorded identity, never by
// guessing from the prompt text.
func (r *Runtime) ResolveTaskContinuation(ctx context.Context, spec types.TaskContinuationSpec) (string, error) {
	if strings.TrimSpace(spec.FlowSessionID) == "" || strings.TrimSpace(spec.CallerSessionID) == "" {
		return "", fmt.Errorf("continue_of requires a flow session and a caller instance")
	}
	teamID := strings.TrimSpace(spec.TeamID)
	if teamID == "" {
		return "", fmt.Errorf("continue_of requires a target team")
	}
	if defs := r.definitions.Snapshot(); defs != nil {
		binding, ok := defs.Flow.Teams[teamID]
		if !ok {
			return "", fmt.Errorf("team %q is not configured in flow", teamID)
		}
		if !binding.EffectiveLifecycle().IsIsolated() {
			return "", fmt.Errorf("team %q uses lifecycle shared; continue_of applies to isolated tasks only", teamID)
		}
	}
	reference := strings.TrimSpace(spec.Reference)
	if reference == "" {
		return "", fmt.Errorf("continue_of requires a task_key or \"last\"")
	}
	tree, err := r.loadTaskTree(ctx, spec.FlowSessionID)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(reference, "last") {
		var newest *TaskNode
		for _, node := range tree.Nodes {
			if node.TaskKey == "" || node.TeamID != teamID || node.DispatchedBy != spec.CallerSessionID {
				continue
			}
			if newest == nil || node.EventSeq > newest.EventSeq {
				newest = node
			}
		}
		if newest == nil {
			return "", fmt.Errorf("no earlier task from this instance for team %q; pass task_key to start a new task", teamID)
		}
		return newest.TaskKey, nil
	}
	var owned []*TaskNode
	foreignTeam := ""
	foreignOwner := ""
	for _, node := range tree.Nodes {
		if node.TaskKey != reference {
			continue
		}
		if node.TeamID != teamID {
			if foreignTeam == "" {
				foreignTeam = node.TeamID
			}
			continue
		}
		if node.DispatchedBy != spec.CallerSessionID {
			if foreignOwner == "" {
				foreignOwner = node.DispatchedBy
			}
			continue
		}
		owned = append(owned, node)
	}
	if len(owned) == 0 {
		switch {
		case foreignOwner != "":
			return "", fmt.Errorf("task %q is owned by %q; only its dispatcher may continue it", reference, foreignOwner)
		case foreignTeam != "":
			return "", fmt.Errorf("task %q belongs to team %q; continue it there", reference, foreignTeam)
		default:
			return "", fmt.Errorf("task %q was not found in this session; pass task_key to start a new task", reference)
		}
	}
	chosen := pickTaskOwner(owned)
	if chosen == nil {
		return "", fmt.Errorf("task %q has no continuable instance", reference)
	}
	return chosen.TaskKey, nil
}
