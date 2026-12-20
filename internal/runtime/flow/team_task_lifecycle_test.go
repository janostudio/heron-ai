package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func newIsolatedRuntimeWithLimits(t *testing.T, limits types.RuntimeLimits) (*Runtime, *fakeTeamRuntime) {
	t.Helper()
	defs := isolatedDefinitions()
	defs.Limits = limits
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	return rt, fake
}

// TestCloseTaskCascadesAndReopenKeepsTheInstance is the P1 lifecycle contract:
// closing is soft (status + timestamp, nothing deleted), and dispatching the
// same task_key afterwards reopens the same instance rather than creating a new
// one.
func TestCloseTaskCascadesAndReopenKeepsTheInstance(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)
	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}

	closed, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)

	info, err := rt.GetTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, info.Status)

	reopened := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, first.TeamSessionID, reopened.TeamSessionID,
		"reopening must reuse the instance, not create a new one")
	require.True(t, reopened.Reopened)

	info, err = rt.GetTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, 1, info.ReopenCount)
	require.Equal(t, types.SessionCompleted, info.Status,
		"the reopened instance ran again and finished")
}

// TestCloseTaskRejectsRunningInstance: a soft close is a state on an idle task,
// not a stop signal. Closing an instance whose round is still running used to
// write closed over it while the round kept executing, so the caller reported
// "stopped" for work that was still going on.
func TestCloseTaskRejectsRunningInstance(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)
	require.True(t, rt.tryMarkTeamBusySeq(session.ID, "dev", 1))
	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}

	_, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.Error(t, err)
	require.Contains(t, err.Error(), "still running")

	info, err := rt.GetTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, info.Status, "a refused close must not write closed")

	rt.clearTeamBusySeq(session.ID, "dev", 1)
	closed, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)
}

// TestCloseTaskRejectsForeignInstance keeps closing behind the same ownership
// rule as continuing.
func TestCloseTaskRejectsForeignInstance(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:someone-else"}
	_, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}

// TestActiveTaskLimitBoundsInFlightWork pins the ceiling: closed tasks do not
// count, so a session that finishes its work can keep dispatching.
func TestActiveTaskLimitBoundsInFlightWork(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{MaxActiveTeamSessions: 1})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	second := dispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "failed", second.Status)
	require.Contains(t, second.Error, "limit 1")

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}
	_, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)

	third := dispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "done", third.Status,
		"a closed task must free its slot")
}

// TestTaskDepthLimitStopsRunawayNesting pins the second ceiling: a task may
// hand work to a sub-task, but only so deep.
func TestTaskDepthLimitStopsRunawayNesting(t *testing.T) {
	rt, _ := newIsolatedRuntimeWithLimits(t, types.RuntimeLimits{MaxTaskContextDepth: 1})
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)

	// The first task instance now dispatches a sub-task: depth 2 > limit 1.
	nested := dispatchTask(t, rt, session.ID, "sub-1", first.TeamSessionID)
	require.Equal(t, "failed", nested.Status)
	require.Contains(t, nested.Error, "nesting depth 2")
}

// TestAuthorizationIsFrozen: a task keeps the permission it was created with.
// Continuing it may repeat that grant, never widen it.
func TestAuthorizationIsFrozen(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)

	grant := &types.AuthorizationGrant{Scopes: []string{"read"}}
	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
		Authorization: grant,
	})
	require.NoError(t, err)
	require.Equal(t, "done", outcome.Status)

	wider := &types.AuthorizationGrant{Scopes: []string{"read", "push"}}
	escalated, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
		Authorization: wider,
	})
	require.NoError(t, err)
	require.Equal(t, "failed", escalated.Status)
	require.Contains(t, escalated.Error, "authorization")

	same := &types.AuthorizationGrant{Scopes: []string{"read"}}
	again, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
		Authorization: same,
	})
	require.NoError(t, err)
	require.Equal(t, "done", again.Status)
}

// TestPendingUserInputIsVisible pins the signal the scheduler uses to let a
// person's follow-up run before more work is started.
func TestPendingUserInputIsVisible(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, turn := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	require.False(t, rt.hasPendingUserInput(ctx, session.ID))
	msg, err := rt.enqueueMessage(ctx, session, turn, addr("default", ""), mailboxKindUser, map[string]any{"input": "hello"})
	require.NoError(t, err)
	require.True(t, rt.hasPendingUserInput(ctx, session.ID))

	_, err = rt.claimMessage(ctx, session, msg)
	require.NoError(t, err)
	require.False(t, rt.hasPendingUserInput(ctx, session.ID))
}

// TestSubscriptionDeliveryIsDeduped: a subscribed source event reaches the task
// once; a retry with the same event id does not run it again.
func TestSubscriptionDeliveryIsDeduped(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
		Subscriptions: []string{"issue-143"},
	})
	require.NoError(t, err)
	require.Equal(t, "done", outcome.Status)

	tasks, err := rt.FindTasksBySubscription(ctx, session.ID, "issue-143")
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "repoA-143", tasks[0].TaskKey)

	target, err := rt.DeliverSubscriptionEvent(ctx, session.ID, "issue-143", "evt-1", "new comment")
	require.NoError(t, err)
	require.Equal(t, "repoA-143", target.TaskKey)

	// Same event id again: no second dispatch.
	_, err = rt.DeliverSubscriptionEvent(ctx, session.ID, "issue-143", "evt-1", "new comment")
	require.NoError(t, err)
	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, box, 1, "a retried event must not be delivered twice")

	_, err = rt.DeliverSubscriptionEvent(ctx, session.ID, "issue-143", "evt-2", "another comment")
	require.NoError(t, err)
	box, err = rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, box, 2)

	_, err = rt.DeliverSubscriptionEvent(ctx, session.ID, "issue-999", "evt-3", "unrelated")
	require.Error(t, err)
}

// TestInterruptedExecutionsArePerInstance: the same Team may have one instance
// running and one interrupted. The live sibling must not hide the interrupted
// one, and must not be reported as interrupted itself.
func TestInterruptedExecutionsArePerInstance(t *testing.T) {
	now := time.Now().UTC()
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, TeamID: "dev",
			TeamSessionID: "fs:dev:1", TeamTurnID: "tt1", CreatedAt: now,
		}},
		{EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, TeamID: "dev",
			TeamSessionID: "fs:dev:2", TeamTurnID: "tt2", CreatedAt: now,
		}},
	}
	got := interruptedExecutions(events, liveIndex{sessions: map[string]bool{"fs:dev:2": true}})
	require.Len(t, got, 1)
	require.Equal(t, "fs:dev:1", got[0].TeamSessionID)
	require.Equal(t, "dev", got[0].TeamID)
}

// TestListTaskTreesGroupsByContext is the ops view: a dispatched task and the
// sub-task it handed out form one tree; an independent task forms another.
func TestListTaskTreesGroupsByContext(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)
	nested := dispatchTask(t, rt, session.ID, "sub-1", first.TeamSessionID)
	require.Equal(t, "done", nested.Status)
	dispatchTask(t, rt, session.ID, "repoB-207", "fs:default")

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}
	trees, err := rt.ListTaskTrees(ctx, spec)
	require.NoError(t, err)
	require.Len(t, trees, 2, "two independent tasks -> two trees")

	var sizes []int
	for _, tree := range trees {
		sizes = append(sizes, len(tree.Tasks))
	}
	require.ElementsMatch(t, []int{1, 2}, sizes,
		"the sub-task must sit in its dispatcher's tree")
}

// TestWakeInheritsTaskContext: a shared dispatcher woken by a task result
// judges that task with the task's context, which is what lets it read the
// records the task produced — while its own output stays session-wide.
func TestWakeInheritsTaskContext(t *testing.T) {
	rt, fake := newIsolatedRuntime(t)
	session, turn := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	msg, err := rt.enqueueResultMessage(ctx, session, turn,
		addr("default", ""),
		map[string]any{
			"team_result":     types.TeamTurnResult{Reply: "dev finished"},
			"task_context_id": "fs:dev:1",
		})
	require.NoError(t, err)

	rt.runMessageTurn(ctx, session, msg)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	require.NotEmpty(t, fake.allSessions)
	seen := fake.allSessions[0]
	require.Equal(t, "fs:dev:1", seen.TaskContextID,
		"the woken shared turn must carry the task context it is judging")
	require.False(t, seen.IsIsolated(),
		"the dispatcher stays shared; only its read view follows the task")
}

// TestCloseTaskCascadesToSubTasks: a sub-task exists to serve its parent, so
// closing the parent closes it too and frees its slot against the active limit.
func TestCloseTaskCascadesToSubTasks(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	parent := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", parent.Status)
	child := dispatchTask(t, rt, session.ID, "sub-1", parent.TeamSessionID)
	require.Equal(t, "done", child.Status)
	other := dispatchTask(t, rt, session.ID, "repoB-207", "fs:default")
	require.Equal(t, "done", other.Status)

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}
	closed, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)

	childSpec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: parent.TeamSessionID}
	childInfo, err := rt.GetTask(ctx, childSpec, "sub-1")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, childInfo.Status,
		"closing a task must close the sub-tasks it handed out")

	otherInfo, err := rt.GetTask(ctx, spec, "repoB-207")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, otherInfo.Status,
		"a task in another task context stays open")

	active, err := rt.activeTaskCount(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 1, active, "only the other tree still counts against the active limit")
}

// TestCloseTaskRefusesWhileASubTaskRuns: the cascade must not write closed over a
// sub-task whose round is still in flight, and the error names the busy one.
func TestCloseTaskRefusesWhileASubTaskRuns(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	parent := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", parent.Status)
	child := dispatchTask(t, rt, session.ID, "sub-1", parent.TeamSessionID)
	require.Equal(t, "done", child.Status)
	require.Equal(t, teamSessionID(session.ID, "dev", 2), child.TeamSessionID)
	require.True(t, rt.tryMarkTeamBusySeq(session.ID, "dev", 2))

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: "fs:default"}
	_, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.Error(t, err)
	require.Contains(t, err.Error(), "sub-1")

	info, err := rt.GetTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, info.Status,
		"a refused close must not write closed on the parent either")

	rt.clearTeamBusySeq(session.ID, "dev", 2)
	closed, err := rt.CloseTask(ctx, spec, "repoA-143")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)
}

// TestCloseTaskFromParentClosesOnlyItsChild: a task context holds the whole
// tree, so closing a task that is not the root must not take its ancestor — the
// caller itself, running its own round — nor its siblings with it.
func TestCloseTaskFromParentClosesOnlyItsChild(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	parent := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", parent.Status)
	first := dispatchTask(t, rt, session.ID, "sub-1", parent.TeamSessionID)
	require.Equal(t, "done", first.Status)
	sibling := dispatchTask(t, rt, session.ID, "sub-2", parent.TeamSessionID)
	require.Equal(t, "done", sibling.Status)
	// The close happens inside the parent's own round, so the parent holds the
	// instance slot while it runs.
	require.True(t, rt.tryMarkTeamBusySeq(session.ID, "dev", 1))
	defer rt.clearTeamBusySeq(session.ID, "dev", 1)

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: parent.TeamSessionID}
	closed, err := rt.CloseTask(ctx, spec, "sub-1")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)

	parentInfo, err := rt.GetTask(ctx, types.TaskCatalogSpec{
		FlowSessionID: session.ID, CallerTeamSessionID: "fs:default",
	}, "repoA-143")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, parentInfo.Status,
		"closing a sub-task must not close the instance that dispatched it")

	siblingInfo, err := rt.GetTask(ctx, spec, "sub-2")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, siblingInfo.Status,
		"closing a sub-task must not close its sibling")

	active, err := rt.activeTaskCount(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 2, active, "only the closed sub-task freed its slot")
}

// TestCloseTaskCascadesToGrandchildrenOnly: the cascade covers the target's
// descendants through the DispatchedBy chain, not everything sharing the
// context.
func TestCloseTaskCascadesToGrandchildrenOnly(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session, _ := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	parent := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	child := dispatchTask(t, rt, session.ID, "sub-1", parent.TeamSessionID)
	require.Equal(t, "done", child.Status)
	grandchild := dispatchTask(t, rt, session.ID, "sub-1-1", child.TeamSessionID)
	require.Equal(t, "done", grandchild.Status)
	sibling := dispatchTask(t, rt, session.ID, "sub-2", parent.TeamSessionID)
	require.Equal(t, "done", sibling.Status)

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: parent.TeamSessionID}
	closed, err := rt.CloseTask(ctx, spec, "sub-1")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)

	childSpec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: child.TeamSessionID}
	grandchildInfo, err := rt.GetTask(ctx, childSpec, "sub-1-1")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, grandchildInfo.Status,
		"a descendant of the target closes with it")

	parentInfo, err := rt.GetTask(ctx, types.TaskCatalogSpec{
		FlowSessionID: session.ID, CallerTeamSessionID: "fs:default",
	}, "repoA-143")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, parentInfo.Status)

	siblingInfo, err := rt.GetTask(ctx, spec, "sub-2")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, siblingInfo.Status)
}

// TestCloseTaskEmptyTaskContextDoesNotCascade: an instance recorded without a
// task context identifies no tree, so closing it must stay limited to itself.
func TestCloseTaskEmptyTaskContextDoesNotCascade(t *testing.T) {
	rt, _ := newIsolatedRuntime(t)
	session := seedMailboxSession(t, rt, "fs-close-empty-context", types.SessionIdle)
	ctx := context.Background()

	seedWaitingInstance(t, rt, session.ID, "dev", 1, "user-task-1")
	seedWaitingInstance(t, rt, session.ID, "dev", 2, "user-task-2")

	spec := types.TaskCatalogSpec{FlowSessionID: session.ID, CallerTeamSessionID: session.ID}
	closed, err := rt.CloseTask(ctx, spec, "user-task-1")
	require.NoError(t, err)
	require.Equal(t, types.SessionClosed, closed.Status)

	other, err := rt.GetTask(ctx, spec, "user-task-2")
	require.NoError(t, err)
	require.NotEqual(t, types.SessionClosed, other.Status,
		"an empty task context identifies nothing to cascade to")
}
