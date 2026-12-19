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
//  2. otherwise the session has exactly one open task waiting for the user.
//
// It only applies when the input names no explicit target (no Team, no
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

	type candidate struct {
		team    string
		taskKey string
	}
	seen := make(map[string]struct{})
	candidates := make([]candidate, 0, 2)
	for _, node := range tree.Nodes {
		binding, ok := defs.Flow.Teams[node.TeamID]
		if !ok || !binding.EffectiveLifecycle().IsIsolated() {
			continue
		}
		taskKey := strings.TrimSpace(node.TaskKey)
		if taskKey == "" || !taskKeyReferenced(in.Text, taskKey) {
			continue
		}
		id := node.TeamID + "\x00" + taskKey
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		candidates = append(candidates, candidate{team: node.TeamID, taskKey: taskKey})
	}
	if len(candidates) > 1 {
		logging.Info("user input names more than one task; leaving it to the entry team", map[string]any{
			"flow_session_id": sessionID,
			"candidates":      len(candidates),
		})
		return in, "", false
	}
	if len(candidates) == 1 {
		in.Team = candidates[0].team
		in.TaskKey = candidates[0].taskKey
		logging.Info("user input routed to existing task", map[string]any{
			"flow_session_id": sessionID,
			"team":            in.Team,
			"task_key":        in.TaskKey,
			"reason":          "task_key_reference",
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
