package flow

import (
	"context"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// resolveUserTaskShortcut routes a person's message straight to an existing
// isolated task when the message names that task's task_key, so it does not
// enter the Flow at the entry Team and walk down.
//
// It only applies when the input names no explicit target (no Team, no
// TaskKey, no NewInstance) and the Flow opts in with allow_user_task_continue.
// A task_key mentioned by two tasks is ambiguous and left to the entry Team;
// so is a key nobody owns yet. The match is a literal whole-token occurrence,
// not semantic guessing.
func (r *Runtime) resolveUserTaskShortcut(ctx context.Context, sessionID string, in types.UserInput) (types.UserInput, bool) {
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue {
		return in, false
	}
	if strings.TrimSpace(in.Team) != "" || strings.TrimSpace(in.TaskKey) != "" || in.NewInstance {
		return in, false
	}
	if strings.TrimSpace(in.Text) == "" {
		return in, false
	}
	instances, err := r.loadTeamInstances(ctx, sessionID)
	if err != nil {
		return in, false
	}

	type candidate struct {
		team    string
		taskKey string
	}
	seen := make(map[string]struct{})
	candidates := make([]candidate, 0, 2)
	for team, list := range instances {
		binding, ok := defs.Flow.Teams[team]
		if !ok || !binding.EffectiveLifecycle().IsIsolated() {
			continue
		}
		for _, instance := range list {
			taskKey := strings.TrimSpace(instance.TaskKey)
			if taskKey == "" || !taskKeyReferenced(in.Text, taskKey) {
				continue
			}
			id := team + "\x00" + taskKey
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			candidates = append(candidates, candidate{team: team, taskKey: taskKey})
		}
	}
	if len(candidates) != 1 {
		if len(candidates) > 1 {
			logging.Info("user input names more than one task; leaving it to the entry team", map[string]any{
				"flow_session_id": sessionID,
				"candidates":      len(candidates),
			})
		}
		return in, false
	}

	in.Team = candidates[0].team
	in.TaskKey = candidates[0].taskKey
	logging.Info("user input routed to existing task", map[string]any{
		"flow_session_id": sessionID,
		"team":            in.Team,
		"task_key":        in.TaskKey,
	})
	return in, true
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
