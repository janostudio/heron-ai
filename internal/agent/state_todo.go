package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// stateStoreForContext resolves the executing instance's store and applies the
// turn's state limits. Shared by the State tool, the todo prompt block and Team
// dispatch validation so all three read the same directory.
func stateStoreForContext(states *state.Store, ctx context.Context) (*state.Store, error) {
	if states == nil {
		return nil, fmt.Errorf("state store is not configured")
	}
	toolScope, _ := types.ToolScopeFromContext(ctx)
	instanceID := state.InstanceKey(toolScope.FlowSessionID, toolScope.TeamSessionID, toolScope.TeamID)
	store, err := states.ForInstance(toolScope.FlowSessionID, instanceID)
	if err != nil {
		return nil, err
	}
	if toolScope.StateMaxChars > 0 || toolScope.StateMaxItems > 0 {
		store = store.ForConfig(types.StateConfig{MaxChars: toolScope.StateMaxChars, MaxItems: toolScope.StateMaxItems})
	}
	return store, nil
}

// unfinishedNextSteps lists the todo items an agent has not closed yet.
func unfinishedNextSteps(ctx context.Context, store *state.Store, agentID string) ([]types.StateItem, error) {
	list, err := store.ListWithMeta(ctx, agentID, state.FieldNextSteps)
	if err != nil {
		return nil, err
	}
	open := make([]types.StateItem, 0, len(list.Items))
	for _, item := range list.Items {
		if item.Status == types.StateStatusCompleted {
			continue
		}
		open = append(open, item)
	}
	return open, nil
}

const (
	stateTodoLedgerLimit = 12
	stateTodoItemRunes   = 120
	stateGoalRunes       = 200
)

func truncateTodoText(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

// todoLedgerText renders the todo block. The completed items are already
// filtered out: the prompt lists what is left to do, so the list shrinks as
// items close. The goal line leads the block when a goal is set.
func todoLedgerText(goal string, items []types.StateItem) string {
	goal = truncateTodoText(goal, stateGoalRunes)
	if goal == "" && len(items) == 0 {
		return ""
	}
	var b strings.Builder
	if goal != "" {
		fmt.Fprintf(&b, "[目标] %s", goal)
	}
	if len(items) == 0 {
		return b.String()
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "[待办清单] 你 State 里尚未完成的 next_steps（共 %d 条；已完成的不显示）", len(items))
	for index, item := range items {
		if index >= stateTodoLedgerLimit {
			fmt.Fprintf(&b, "\n- 另有 %d 条未列出", len(items)-stateTodoLedgerLimit)
			break
		}
		status := item.Status
		if status == "" {
			status = types.StateStatusPending
		}
		fmt.Fprintf(&b, "\n- [%s] %s  %s", status, item.ID, truncateTodoText(item.Text, stateTodoItemRunes))
	}
	b.WriteString("\n派发对应任务时可在 Team(todo_refs=[...]) 里传本清单条目的编号（B<n> 或条目 id）；完成一项后立即用 State(action=\"update\", field=\"next_steps\", id=<条目id>, status=\"completed\") 关闭；需要全文用 State(action=\"list\", field=\"next_steps\")。")
	return b.String()
}

// stateTodoBlock builds the per-turn goal/todo block for one agent, or "" when
// the agent has no state, no State tool, or neither a goal nor open todos.
// Failures are swallowed: a prompt convenience must never break the turn.
func (t *TurnLoop) stateTodoBlock(ctx context.Context, agent types.AgentConfig) string {
	if t == nil || t.states == nil || !agent.Tools.HasBuiltin("State") {
		return ""
	}
	agentID := currentAgentID(ctx)
	if agentID == "" {
		return ""
	}
	store, err := stateStoreForContext(t.states, ctx)
	if err != nil {
		return ""
	}
	goal := ""
	if list, goalErr := store.ListWithMeta(ctx, agentID, state.FieldGoal); goalErr == nil {
		goal = list.Goal
	}
	items, err := unfinishedNextSteps(ctx, store, agentID)
	if err != nil {
		items = nil
	}
	return todoLedgerText(goal, items)
}

// todoRefOf reads the todo reference an item text starts with ("B1 ...",
// "B1: ...", "B1｜..."). Anything not starting with B<digits> has no ref.
func todoRefOf(text string) string {
	s := strings.TrimSpace(text)
	s = strings.TrimLeft(s, "[（(【 ")
	if len(s) < 2 || (s[0] != 'B' && s[0] != 'b') {
		return ""
	}
	end := 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 1 {
		return ""
	}
	return strings.ToUpper(s[:end])
}

// openTodoRefs maps the B references of the agent's unfinished next_steps to
// their items. Ref extraction is the same one Team dispatch validation and the
// todo block rely on.
func openTodoRefs(ctx context.Context, store *state.Store, agentID string) (map[string]types.StateItem, error) {
	items, err := unfinishedNextSteps(ctx, store, agentID)
	if err != nil {
		return nil, err
	}
	refs := map[string]types.StateItem{}
	for _, item := range items {
		if item.ID != "" {
			refs[strings.ToUpper(item.ID)] = item
		}
		if ref := todoRefOf(item.Text); ref != "" {
			refs[ref] = item
		}
	}
	return refs, nil
}

func sortedTodoRefs(refs map[string]types.StateItem) []string {
	out := make([]string, 0, len(refs))
	for ref := range refs {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}
