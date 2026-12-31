package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func newTodoTestContext(t *testing.T) (context.Context, types.AgentConfig, *state.Store) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	states := state.NewStore(files, state.Limits{})
	agent := types.AgentConfig{Name: "dev-lead", Tools: types.ToolConfig{Builtin: []string{"State"}}}
	req := types.AgentRequest{
		FlowSessionID: "fs-todo",
		TeamSessionID: "fs-todo:dev-lead",
		TeamID:        "dev-lead",
		CallID:        "dev-lead",
	}
	ctx := withSpawnIdentity(context.Background(), agent, req)
	return ctx, agent, states
}

func TestTodoRefOfReadsLeadingBReference(t *testing.T) {
	require.Equal(t, "B1", todoRefOf("B1 fix staging anchor"))
	require.Equal(t, "B12", todoRefOf("[b12]: 写坏 settings 不落盘"))
	require.Equal(t, "", todoRefOf("fix B1 later"))
	require.Equal(t, "", todoRefOf("B"))
	require.Equal(t, "", todoRefOf(""))
}

func TestUnfinishedNextStepsHidesCompleted(t *testing.T) {
	ctx, _, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	_, err = store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B1 staging anchor", "", "dev-lead")
	require.NoError(t, err)
	_, err = store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B2 cron flock", "", "dev-lead")
	require.NoError(t, err)
	done, err := store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B0 already done", "", "dev-lead")
	require.NoError(t, err)
	require.NoError(t, store.Update(ctx, "dev-lead", state.FieldNextSteps, done.ID, "", types.StateStatusCompleted, "dev-lead"))

	items, err := unfinishedNextSteps(ctx, store, "dev-lead")
	require.NoError(t, err)
	require.Len(t, items, 2)

	text := todoLedgerText("", items)
	require.Contains(t, text, "[待办清单]")
	require.Contains(t, text, "共 2 条")
	require.Contains(t, text, "B1 staging anchor")
	require.Contains(t, text, "B2 cron flock")
	require.NotContains(t, text, "B0 already done")
	require.Contains(t, text, `State(action="update", field="next_steps"`)
}

func TestTodoLedgerTextCapsRows(t *testing.T) {
	items := make([]types.StateItem, 0, 15)
	for i := 0; i < 15; i++ {
		items = append(items, types.StateItem{ID: "i-x", Text: "B1 item", Status: types.StateStatusPending})
	}
	text := todoLedgerText("", items)
	require.Contains(t, text, "共 15 条")
	require.Contains(t, text, "另有 3 条未列出")
}

func TestStateTodoBlockInjectedForStateAgents(t *testing.T) {
	ctx, agent, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	_, err = store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B1 staging anchor", "", "dev-lead")
	require.NoError(t, err)

	loop := &TurnLoop{states: states}
	block := loop.stateTodoBlock(ctx, agent)
	require.Contains(t, block, "B1 staging anchor")

	// An agent without the State tool never gets the block.
	noState := agent
	noState.Tools = types.ToolConfig{Builtin: []string{"Read"}}
	require.Empty(t, loop.stateTodoBlock(ctx, noState))
}

func TestTeamToolTodoRefsRejectClosedOrUnknown(t *testing.T) {
	ctx, _, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	_, err = store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B1 staging anchor", "", "dev-lead")
	require.NoError(t, err)
	closed, err := store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B2 closed item", "", "dev-lead")
	require.NoError(t, err)
	require.NoError(t, store.Update(ctx, "dev-lead", state.FieldNextSteps, closed.ID, "", types.StateStatusCompleted, "dev-lead"))

	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "ok"}}
	tool := NewTeamTool(runner)
	tool.SetStateStore(states)

	result, err := tool.Execute(ctx, map[string]any{
		"subagent_type": "coding",
		"prompt":        "修 B1",
		"description":   "修 staging anchor",
		"todo_refs":     []any{"B1"},
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, []string{"B1"}, runner.specs[0].TodoRefs)

	before := len(runner.specs)
	closedResult, err := tool.Execute(ctx, map[string]any{
		"subagent_type": "coding",
		"prompt":        "再修 B2",
		"description":   "关闭项",
		"todo_refs":     []any{"B2", "B9"},
	})
	require.NoError(t, err)
	require.False(t, closedResult.Success)
	require.Contains(t, closedResult.Error, "B2")
	require.Contains(t, closedResult.Error, "B9")
	require.Contains(t, closedResult.Error, "当前未完成：B1")
	require.Len(t, runner.specs, before)
}

type fakeToolTaskStore struct {
	tasks []types.ToolTask
}

func (s *fakeToolTaskStore) Save(_ context.Context, task types.ToolTask) error {
	for i := range s.tasks {
		if s.tasks[i].ID == task.ID {
			s.tasks[i] = task
			return nil
		}
	}
	s.tasks = append(s.tasks, task)
	return nil
}

func (s *fakeToolTaskStore) Load(_ context.Context, id string) (*types.ToolTask, error) {
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			task := s.tasks[i]
			return &task, nil
		}
	}
	return nil, nil
}

func (s *fakeToolTaskStore) List(_ context.Context) ([]types.ToolTask, error) {
	return s.tasks, nil
}

func (s *fakeToolTaskStore) Delete(_ context.Context, id string) error {
	kept := s.tasks[:0]
	for _, task := range s.tasks {
		if task.ID != id {
			kept = append(kept, task)
		}
	}
	s.tasks = kept
	return nil
}

func TestTeamToolReusesCompletedDedupeDispatch(t *testing.T) {
	ctx, _, _ := newTodoTestContext(t)
	taskStore := &fakeToolTaskStore{tasks: []types.ToolTask{{
		ID:            "task-1",
		FlowSessionID: "fs-todo",
		ToolName:      TeamRunToolName,
		Status:        types.ToolTaskCompleted,
		Result:        &types.ToolResult{Success: true, Content: "检查已通过：0 个问题"},
		Arguments: map[string]any{
			"team_id":    "check",
			"dedupe_key": "check:t1:rev1",
			"dispatched_by": map[string]any{
				"team_session_id": "fs-todo:dev-lead",
			},
		},
	}}}
	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "runner ran"}}
	tool := NewTeamTool(runner)
	tool.SetTaskRunner(NewAsyncToolExecutor(taskStore, nil))

	result, err := tool.Execute(ctx, map[string]any{
		"subagent_type": "check",
		"prompt":        "审 rev1",
		"description":   "复审",
		"dedupe_key":    "check:t1:rev1",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, "检查已通过：0 个问题")
	require.Contains(t, result.Content, "未重复执行")
	require.Empty(t, runner.specs)

	// An in-flight duplicate gets the handle instead of a second turn.
	taskStore.tasks[0].Status = types.ToolTaskRunning
	taskStore.tasks[0].Result = nil
	result, err = tool.Execute(ctx, map[string]any{
		"subagent_type": "check",
		"prompt":        "审 rev1",
		"description":   "复审",
		"dedupe_key":    "check:t1:rev1",
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, "还在进行中")
	require.Contains(t, result.Content, "task-1")
	require.Empty(t, runner.specs)

	// A failed previous attempt is not reused: retrying it is legitimate.
	taskStore.tasks[0].Status = types.ToolTaskFailed
	taskStore.tasks[0].Result = nil
	require.Nil(t, tool.reuseDedupeDispatch(ctx, "check", "check:t1:rev1"))
	require.Empty(t, runner.specs)
}

func TestTeamToolTodoRefsAcceptItemID(t *testing.T) {
	ctx, _, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	added, err := store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "plain todo without a B prefix", "", "dev-lead")
	require.NoError(t, err)

	runner := &stubTeamRunner{answer: types.TeamCallOutcome{Status: "done", Reply: "ok"}}
	tool := NewTeamTool(runner)
	tool.SetStateStore(states)

	result, err := tool.Execute(ctx, map[string]any{
		"subagent_type": "coding",
		"prompt":        "做这条 todo",
		"description":   "todo by id",
		"todo_refs":     []any{added.ID},
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, []string{added.ID}, runner.specs[0].TodoRefs)
}

func TestStateTodoBlockGoalLineLeadsTodoBlock(t *testing.T) {
	ctx, agent, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	require.NoError(t, store.SetGoal(ctx, "dev-lead", "把 H5 goal 行放进 reminder"))
	_, err = store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B1 staging anchor", "", "dev-lead")
	require.NoError(t, err)

	loop := &TurnLoop{states: states}
	block := loop.stateTodoBlock(ctx, agent)
	require.Contains(t, block, "[目标] 把 H5 goal 行放进 reminder")
	require.Contains(t, block, "[待办清单]")
	require.True(t, strings.HasPrefix(block, "[目标] 把 H5 goal 行放进 reminder\n[待办清单]"))
	require.Contains(t, block, "B1 staging anchor")
}

func TestStateTodoBlockGoalOnlyStillRenders(t *testing.T) {
	ctx, agent, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	require.NoError(t, store.SetGoal(ctx, "dev-lead", "只有目标"))

	loop := &TurnLoop{states: states}
	block := loop.stateTodoBlock(ctx, agent)
	require.Equal(t, "[目标] 只有目标", block)
}

func TestStateTodoBlockEmptyGoalKeepsLegacyOutput(t *testing.T) {
	ctx, agent, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	added, err := store.AddEntry(ctx, "dev-lead", state.FieldNextSteps, "B1 staging anchor", "", "dev-lead")
	require.NoError(t, err)

	loop := &TurnLoop{states: states}
	block := loop.stateTodoBlock(ctx, agent)
	expected := "[待办清单] 你 State 里尚未完成的 next_steps（共 1 条；已完成的不显示）\n- [pending] " + added.ID + "  B1 staging anchor\n派发对应任务时可在 Team(todo_refs=[...]) 里传本清单条目的编号（B<n> 或条目 id）；完成一项后立即用 State(action=\"update\", field=\"next_steps\", id=<条目id>, status=\"completed\") 关闭；需要全文用 State(action=\"list\", field=\"next_steps\")。"
	require.Equal(t, expected, block)
	require.NotContains(t, block, "[目标]")
	require.NotContains(t, block, "\n\n")

	// A whitespace-only goal is treated as no goal.
	require.NoError(t, store.SetGoal(ctx, "dev-lead", "   "))
	require.Equal(t, expected, loop.stateTodoBlock(ctx, agent))
}

func TestStateTodoBlockEmptyGoalAndTodosReturnsEmpty(t *testing.T) {
	ctx, agent, states := newTodoTestContext(t)
	store, err := states.ForInstance("fs-todo", "fs-todo:dev-lead")
	require.NoError(t, err)
	require.NoError(t, store.SetGoal(ctx, "dev-lead", ""))

	loop := &TurnLoop{states: states}
	require.Empty(t, loop.stateTodoBlock(ctx, agent))
}

func TestTodoLedgerTextTruncatesLongGoal(t *testing.T) {
	long := strings.Repeat("目", 250)
	text := todoLedgerText(long, nil)
	require.True(t, strings.HasPrefix(text, "[目标] "))
	goal := strings.TrimPrefix(text, "[目标] ")
	require.Equal(t, 201, len([]rune(goal)))
	require.True(t, strings.HasSuffix(goal, "…"))
	require.Equal(t, strings.Repeat("目", 200)+"…", goal)
}
