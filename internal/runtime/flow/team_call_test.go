package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// memoryTaskStore is the minimum the pending-call check needs.
type memoryTaskStore struct {
	mu    sync.Mutex
	tasks []types.ToolTask
}

func (s *memoryTaskStore) Save(_ context.Context, task types.ToolTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks = append(s.tasks, task)
	return nil
}

func (s *memoryTaskStore) Load(_ context.Context, id string) (*types.ToolTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			task := s.tasks[i]
			return &task, nil
		}
	}
	return nil, nil
}

func (s *memoryTaskStore) List(_ context.Context) ([]types.ToolTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]types.ToolTask(nil), s.tasks...), nil
}

func (s *memoryTaskStore) Delete(_ context.Context, _ string) error { return nil }

// "这轮在等下游"和"这轮给了结论"只能由引擎判断：它看得到还有没有未完成的 Team
// 调用。客户端如果按 origin 或文本猜，会把最终结论也当成进度。
func TestHasPendingTeamCall(t *testing.T) {
	store := &memoryTaskStore{}
	rt := &Runtime{}
	rt.SetTaskStore(store)

	require.False(t, rt.hasPendingTeamCall(context.Background(), "fs-1"),
		"没有任务时不算等待")

	store.tasks = []types.ToolTask{
		{ID: "t1", FlowSessionID: "fs-1", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskRunning},
	}
	require.True(t, rt.hasPendingTeamCall(context.Background(), "fs-1"),
		"运行中的 Team 调用说明本轮是进度")

	store.tasks = []types.ToolTask{
		{ID: "t1", FlowSessionID: "fs-1", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskCompleted},
	}
	require.False(t, rt.hasPendingTeamCall(context.Background(), "fs-1"),
		"已完成时本轮就是结论")

	store.tasks = []types.ToolTask{
		{ID: "t2", FlowSessionID: "fs-other", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskRunning},
	}
	require.False(t, rt.hasPendingTeamCall(context.Background(), "fs-1"),
		"别的会话的任务不影响本会话")
}

// 调用方只关心被调用方给的结果，不关心它让谁干活。所以"它派下去了"这个中间
// 事实不能作为结果返回；判断"它是否还在派"必须按发起方过滤，否则会把别的
// Team 的调用算进来，永远等不到收口。
func TestHasPendingTeamCallFromFiltersByCaller(t *testing.T) {
	store := &memoryTaskStore{tasks: []types.ToolTask{
		{ID: "t1", FlowSessionID: "fs-1", ToolName: types.ToolNameTeamRun,
			Status: types.ToolTaskRunning, Arguments: map[string]any{"caller_team": "owner"}},
		{ID: "t2", FlowSessionID: "fs-1", ToolName: types.ToolNameTeamRun,
			Status: types.ToolTaskCompleted, Arguments: map[string]any{"caller_team": "default"}},
	}}
	rt := &Runtime{}
	rt.SetTaskStore(store)

	require.True(t, rt.hasPendingTeamCallFrom(context.Background(), "fs-1", "owner"),
		"owner 自己的调用还在跑")
	require.False(t, rt.hasPendingTeamCallFrom(context.Background(), "fs-1", "default"),
		"default 的调用已完成，不能算作 owner 的未完成")
	require.False(t, rt.hasPendingTeamCallFrom(context.Background(), "fs-other", "owner"),
		"别的会话不影响本会话")
}

// 本次派发之前就已启动的下游调用属于上一个 dispatch，不能拿来扣住本次的结论。
func TestHasPendingTeamCallSinceIgnoresEarlierDispatchCalls(t *testing.T) {
	earlier := time.Date(2026, 12, 20, 7, 22, 0, 0, time.UTC)
	store := &memoryTaskStore{tasks: []types.ToolTask{{
		ID: "t1", FlowSessionID: "fs-1", ToolName: types.ToolNameTeamRun,
		Status: types.ToolTaskRunning, CreatedAt: earlier,
		Arguments: map[string]any{"caller_team": "owner"},
	}}}
	rt := &Runtime{}
	rt.SetTaskStore(store)

	require.True(t, rt.hasPendingTeamCallSince(context.Background(), "fs-1", "owner", earlier.Add(-time.Minute)))
	require.False(t, rt.hasPendingTeamCallSince(context.Background(), "fs-1", "owner", earlier.Add(time.Minute)),
		"a call created before this dispatch does not hold its answer back")
	require.True(t, rt.hasPendingTeamCallSince(context.Background(), "fs-1", "owner", time.Time{}),
		"an empty since counts every pending call")
}
