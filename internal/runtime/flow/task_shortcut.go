package flow

import (
	"context"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// resolveUserTaskShortcut routes a person's message straight to an existing
// isolated task, bypassing the entry Team:
//
//  1. the message names that task's task_key as a whole token;
//  2. otherwise the session has exactly one open task waiting for the user's
//     input (awaiting=user, set when a call stopped to ask the user).
//
// A task that ended normally is not waiting for the user: follow-ups to it stay
// with the entry Team, which continues the task through Team(continue_of=…).
// The shortcut only applies when the input names no explicit target (no Team, no
// TaskKey, no NewInstance) and the Flow opts in with allow_user_task_continue.
// Two matching tasks are ambiguous and left to the entry Team. The task_key
// match is a literal occurrence, not semantic guessing.
func (r *Runtime) resolveUserTaskShortcut(ctx context.Context, sessionID string, in types.UserInput) (types.UserInput, bool) {
	in, _, ok := r.resolveUserTaskShortcutWithReason(ctx, sessionID, in)
	return in, ok
}

func (r *Runtime) resolveUserTaskShortcutWithReason(ctx context.Context, sessionID string, in types.UserInput) (types.UserInput, string, bool) {
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue {
		return in, "", false
	}
	if strings.TrimSpace(in.Team) != "" || strings.TrimSpace(in.TaskKey) != "" || in.NewInstance {
		return in, "", false
	}
	if strings.TrimSpace(in.Text) == "" {
		return in, "", false
	}
	tree, err := r.loadTaskTree(ctx, sessionID)
	if err != nil {
		return in, "", false
	}

	referencedKeys := make(map[string]struct{}, 2)
	candidatesByKey := make(map[string][]*TaskNode, 2)
	for _, node := range tree.Nodes {
		binding, ok := defs.Flow.Teams[node.TeamID]
		if !ok || !binding.EffectiveLifecycle().IsIsolated() {
			continue
		}
		taskKey := strings.TrimSpace(node.TaskKey)
		if taskKey == "" || !taskKeyReferenced(in.Text, taskKey) {
			continue
		}
		referencedKeys[taskKey] = struct{}{}
		candidatesByKey[taskKey] = append(candidatesByKey[taskKey], node)
	}
	if len(referencedKeys) > 1 {
		logging.Info("user input names more than one task; leaving it to the entry team", map[string]any{
			"flow_session_id": sessionID,
			"keys":            len(referencedKeys),
		})
		return in, "", false
	}
	for taskKey, nodes := range candidatesByKey {
		chosen := pickTaskOwner(nodes)
		if chosen == nil {
			continue
		}
		in.Team = chosen.TeamID
		in.TaskKey = taskKey
		logging.Info("user input routed to existing task", map[string]any{
			"flow_session_id": sessionID,
			"team":            in.Team,
			"task_key":        in.TaskKey,
			"reason":          "task_key_reference",
			"candidates":      len(nodes),
		})
		return in, "task_key_reference", true
	}

	if waiting := tree.uniqueWaitingTask(defs); waiting != nil {
		in.Team = waiting.TeamID
		in.TaskKey = waiting.TaskKey
		logging.Info("user input routed to waiting task", map[string]any{
			"flow_session_id": sessionID,
			"team":            in.Team,
			"task_key":        in.TaskKey,
			"reason":          "unique_waiting_owner",
		})
		return in, "unique_waiting_owner", true
	}
	return in, "", false
}

// taskKeyReferenced reports whether key appears in text as a whole token:
// characters allowed inside a task_key cannot sit directly against either end,
// so "task-1" does not match inside "task-12" or "my-task-1".
func taskKeyReferenced(text, key string) bool {
	if key == "" {
		return false
	}
	for offset := 0; offset <= len(text)-len(key); {
		pos := strings.Index(text[offset:], key)
		if pos < 0 {
			return false
		}
		start := offset + pos
		end := start + len(key)
		if (start == 0 || !isTaskKeyRune(text[start-1])) &&
			(end == len(text) || !isTaskKeyRune(text[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func isTaskKeyRune(b byte) bool {
	return b >= 'a' && b <= 'z' ||
		b >= 'A' && b <= 'Z' ||
		b >= '0' && b <= '9' ||
		b == '-' || b == '_' || b == '.'
}

// pickTaskOwner chooses among the instances that carry one task_key, so a
// task_key shared by several Teams (analyze/challenge/coding/check on the same
// task) is not simply ambiguous: an instance waiting for the user wins, then
// the most recently active open instance, and a closed Instances set falls back
// to the most recently touched one (a dispatch reopens it).
func pickTaskOwner(nodes []*TaskNode) *TaskNode {
	if len(nodes) == 0 {
		return nil
	}
	if len(nodes) == 1 {
		return nodes[0]
	}
	var waiting []*TaskNode
	for _, node := range nodes {
		if !node.Closed && node.Awaiting == types.AwaitingUser {
			waiting = append(waiting, node)
		}
	}
	if len(waiting) == 1 {
		return waiting[0]
	}
	var best *TaskNode
	for _, node := range nodes {
		if best == nil {
			best = node
			continue
		}
		if node.Closed != best.Closed {
			if !node.Closed {
				best = node
			}
			continue
		}
		if node.EventSeq > best.EventSeq {
			best = node
		}
	}
	return best
}
