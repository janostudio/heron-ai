package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func durableDispatchTask(t *testing.T, rt *Runtime, sessionID, taskKey, dispatcher string) types.TeamCallOutcome {
	t.Helper()
	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: sessionID,
		TeamID:        "dev",
		TaskKey:       taskKey,
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: dispatcher},
		DurableTask:   true,
	})
	require.NoError(t, err)
	return outcome
}

// AC-10：queue 模式下上限已满不立即失败，前一实例 close 后排队中的派发成功。
func TestTaskSessionOverflowQueueWaitsForSlot(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowQueue,
		TaskSessionOverflowTimeoutMs: 2000,
	})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	first := durableDispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)

	type dispatched struct {
		outcome types.TeamCallOutcome
		err     error
	}
	done := make(chan dispatched, 1)
	go func() {
		outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
			FlowSessionID: session.ID,
			TeamID:        "dev",
			TaskKey:       "repoB-207",
			DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
			DurableTask:   true,
		})
		done <- dispatched{outcome: outcome, err: err}
	}()

	select {
	case got := <-done:
		t.Fatalf("a queued dispatch must wait for the slot, not return at once: %+v", got)
	case <-time.After(150 * time.Millisecond):
	}

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}
	_, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "done", got.outcome.Status,
			"closing the active instance frees the slot for the queued dispatch")
	case <-time.After(3 * time.Second):
		t.Fatal("the queued dispatch did not proceed after the slot was freed")
	}
}

// AC-10：等待超过超时后返回可读错误，含 limit 与 close 提示。
func TestTaskSessionOverflowQueueTimesOutWithReadableError(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowQueue,
		TaskSessionOverflowTimeoutMs: 50,
	})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	first := durableDispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)

	started := time.Now()
	second := durableDispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "failed", second.Status)
	require.Contains(t, second.Error, "limit 1")
	require.Contains(t, second.Error, "still has")
	require.Contains(t, second.Error, "TeamSession(action=close)",
		"the timeout error must say how to free a slot")
	require.GreaterOrEqual(t, time.Since(started), 40*time.Millisecond,
		"queue mode must actually wait, not fail immediately")
}

// AC-11：fail 模式与旧行为逐字一致：立即失败，文案不变。
func TestTaskSessionOverflowFailFailsImmediately(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowFail,
		TaskSessionOverflowTimeoutMs: 2000,
	})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	first := durableDispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)

	started := time.Now()
	second := durableDispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "failed", second.Status)
	require.Contains(t, second.Error, "session already has 1 active task instances (limit 1)")
	require.Contains(t, second.Error, "close finished tasks with TeamSession(action=close) before dispatching more")
	require.Less(t, time.Since(started), 500*time.Millisecond,
		"fail mode must not wait for the slot")
}

// 用户入口同步路径不受 queue 配置影响：person 的 turn 不能被上限阻塞。
func TestUserStartedDispatchAlwaysFailsAtCeiling(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowQueue,
		TaskSessionOverflowTimeoutMs: 2000,
	})
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-user-ceiling", types.SessionIdle)
	_, err := rt.HandleUserInput(ctx, session.ID, types.UserInput{Team: "dev", NewInstance: true, Text: "@dev one"})
	require.NoError(t, err)

	instances, err := rt.loadTeamInstances(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, instances["dev"], 1)
	open := instances["dev"][0]
	open.Status = types.SessionRunning
	open.ClosedAt = nil
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamSessionUpdated, FlowSessionID: session.ID},
		Payload:     map[string]any{"team_session": open},
	}))

	started := time.Now()
	_, err = rt.HandleUserInput(ctx, session.ID, types.UserInput{Team: "dev", NewInstance: true, Text: "@dev two"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "limit 1")
	require.Contains(t, err.Error(), "close a finished task")
	require.Less(t, time.Since(started), 500*time.Millisecond,
		"a person's turn must fail at the ceiling instead of queueing")
}

// check 与预留必须是同一把锁内的一个步骤：满额释放后 N 个 waiter 同时被唤醒
// 时只能有 1 个通过上限（active + pending <= limit），其余继续排队直至超时。
func TestTaskSlotReservationAdmitsOnlyOneConcurrentWaiter(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowQueue,
		TaskSessionOverflowTimeoutMs: 200,
	})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	// Active = 0: the ceiling is free, and N goroutines ask at once. With an
	// atomic check+reserve exactly one takes the slot and the rest time out.
	const waiters = 4
	type admitted struct {
		slot *taskSlotReservation
		err  error
	}
	results := make(chan admitted, waiters)
	start := make(chan struct{})
	limits := types.RuntimeLimits{
		MaxActiveTeamSessions:        1,
		TaskSessionOverflow:          types.TaskSessionOverflowQueue,
		TaskSessionOverflowTimeoutMs: 200,
		MaxTaskContextDepth:          10,
	}
	plan := taskDispatch{sessionSeq: 1, created: true, depth: 1}
	for i := 0; i < waiters; i++ {
		go func() {
			<-start
			slot, err := rt.checkTaskLimits(ctx, session.ID, plan, limits, "close a task", true)
			results <- admitted{slot: slot, err: err}
		}()
	}
	close(start)

	var held *taskSlotReservation
	succeeded := 0
	for i := 0; i < waiters; i++ {
		got := <-results
		if got.err == nil {
			succeeded++
			held = got.slot
		}
	}
	require.Equal(t, 1, succeeded,
		"the check and the slot reservation must be one locked step: only one waiter may pass")
	require.NotNil(t, held)

	// Releasing the reservation lets the next dispatch take the slot again.
	held.Release()
	next, err := rt.checkTaskLimits(ctx, session.ID, plan, limits, "close a task", true)
	require.NoError(t, err)
	require.NotNil(t, next)
	next.Release()

	// A released slot returns to zero pending, so the counter cannot go negative.
	held.Release()
	rt.taskSlotMu.Lock()
	pending := rt.taskSlotsPending[session.ID]
	rt.taskSlotMu.Unlock()
	require.Equal(t, 0, pending)
}
