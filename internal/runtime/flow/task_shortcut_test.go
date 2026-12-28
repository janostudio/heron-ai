package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func newTaskShortcutRuntime(t *testing.T, allow bool) (*Runtime, *fakeTeamRuntime) {
	t.Helper()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = allow
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	return rt, fake
}

func TestTaskShortcutMatchesReferencedTaskKey(t *testing.T) {
	rt, _ := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-shortcut-match", types.SessionIdle)

	first := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "done", first.Status)

	in, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续 repoA-143，把 14:02 那段也加上"})
	require.True(t, ok)
	require.Equal(t, "dev", in.Team)
	require.Equal(t, "repoA-143", in.TaskKey)

	// The match is whole-token: another key that merely contains this one must
	// not be claimed, and prose that embeds it inside a longer word is prose.
	_, ok = rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "别动 repoA-1430"})
	require.False(t, ok)
	_, ok = rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "看看 my-repoA-143 的日志"})
	require.False(t, ok)
}

func TestTaskShortcutIsAmbiguousWithTwoReferencedTasks(t *testing.T) {
	rt, _ := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-shortcut-ambiguous", types.SessionIdle)

	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)
	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoB-207", "fs:default").Status)

	_, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "repoA-143 和 repoB-207 都看一下"})
	require.False(t, ok, "two referenced tasks are not a unique match")

	in, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "repoB-207 那个先别动"})
	require.True(t, ok)
	require.Equal(t, "repoB-207", in.TaskKey)
}

func TestTaskShortcutNeedsOptInAndNoExplicitTarget(t *testing.T) {
	ctx := context.Background()

	off, _ := newTaskShortcutRuntime(t, false)
	session := seedMailboxSession(t, off, "fs-shortcut-off", types.SessionIdle)
	require.Equal(t, "done", dispatchTask(t, off, session.ID, "repoA-143", "fs:default").Status)
	_, ok := off.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续 repoA-143"})
	require.False(t, ok, "a flow that has not opted in leaves the message at the entry team")

	on, _ := newTaskShortcutRuntime(t, true)
	session = seedMailboxSession(t, on, "fs-shortcut-explicit", types.SessionIdle)
	require.Equal(t, "done", dispatchTask(t, on, session.ID, "repoA-143", "fs:default").Status)
	_, ok = on.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续 repoA-143", Team: "default"})
	require.False(t, ok, "an explicit Team target is never overridden by the shortcut")
}

func TestUserInputTaskShortcutBypassesEntryTeam(t *testing.T) {
	rt, fake := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-shortcut-turn", types.SessionIdle)

	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)
	fake.mu.Lock()
	require.Len(t, fake.devSessions, 1, "the dispatch ran the task once")
	fake.mu.Unlock()

	_, err := rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "继续 repoA-143"})
	require.NoError(t, err)

	fake.mu.Lock()
	require.Len(t, fake.devSessions, 2, "the referenced task's instance runs the message")
	ran := fake.devSessions[1]
	require.False(t, fake.activated, "the entry team must not run for an addressed task")
	fake.mu.Unlock()
	require.Equal(t, "repoA-143", ran.TaskKey)
	require.Equal(t, 1, ran.SessionSeq, "the same instance takes the continued task")
	require.Equal(t, 2, ran.DispatchCount)

	// Ownership stays with the original dispatcher: continuing a task as the
	// person in the session must not take the task away from its Team.
	instances, err := rt.loadTeamInstances(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, instances["dev"], 1)
	require.NotNil(t, instances["dev"][0].DispatchedBy)
	require.Equal(t, "fs:default", instances["dev"][0].DispatchedBy.TeamSessionID)
}

func seedWaitingInstance(t *testing.T, rt *Runtime, sessionID, teamID string, seq int, taskKey string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionCreated,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID(sessionID, teamID, seq),
		},
		Payload: map[string]any{"team_session": types.TeamSession{
			ID:            teamSessionID(sessionID, teamID, seq),
			FlowSessionID: sessionID,
			TeamID:        teamID,
			SessionSeq:    seq,
			Lifecycle:     types.TeamLifecycleIsolated,
			TaskKey:       taskKey,
			DispatchedBy:  &types.TeamSessionRef{TeamSessionID: sessionID},
			Status:        types.SessionIdle,
		}},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID(sessionID, teamID, seq),
			TeamID:        teamID,
		},
		Payload: map[string]any{
			"stop_reason": string(types.StopEndTurn),
			"awaiting":    string(types.AwaitingUser),
		},
	}))
}

func TestTaskTreeUniqueWaitingOwnerRoutesWithoutTaskKey(t *testing.T) {
	rt, fake := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-waiting-owner", types.SessionIdle)
	seedWaitingInstance(t, rt, session.ID, "dev", 1, "user-task-1")

	tree, err := rt.loadTaskTree(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, tree.Nodes, 1)
	require.Equal(t, types.AwaitingUser, tree.Nodes[teamSessionID(session.ID, "dev", 1)].Awaiting)

	view, err := rt.TaskTree(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, view.Nodes, 1)
	require.Equal(t, "dev", view.Nodes[0].TeamID)
	require.Equal(t, string(types.AwaitingUser), view.Nodes[0].Awaiting)
	require.Equal(t, []string{teamSessionID(session.ID, "dev", 1)}, view.ByTaskKey["user-task-1"])

	in, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "就按刚才说的办"})
	require.True(t, ok, "a sole waiting task claims an unaddressed follow-up")
	require.Equal(t, "dev", in.Team)
	require.Equal(t, "user-task-1", in.TaskKey)

	_, err = rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "继续"})
	require.NoError(t, err)
	fake.mu.Lock()
	require.Len(t, fake.devSessions, 1)
	require.Equal(t, "user-task-1", fake.devSessions[0].TaskKey)
	require.False(t, fake.activated, "the entry team must not run")
	fake.mu.Unlock()
}

func TestTaskTreeTwoWaitingOwnersAreNotGuessed(t *testing.T) {
	rt, _ := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-waiting-two", types.SessionIdle)
	seedWaitingInstance(t, rt, session.ID, "dev", 1, "user-task-1")
	seedWaitingInstance(t, rt, session.ID, "dev", 2, "user-task-2")

	_, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续"})
	require.False(t, ok, "two waiting tasks are ambiguous and fall back to the entry team")
}

func TestTaskBriefAndSummaryRecordsPublished(t *testing.T) {
	rt, _ := newTaskShortcutRuntime(t, true)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-task-records", types.SessionIdle)
	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)

	_, err := rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "继续 repoA-143"})
	require.NoError(t, err)

	names := publishedRecordNames(t, rt, session.ID)
	require.Contains(t, names, "TaskBrief")
	require.Contains(t, names, "TaskSummary")

	events, err := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, err)
	found := false
	for _, event := range events {
		if event.Type != types.EventUserInputRouted {
			continue
		}
		require.Equal(t, "repoA-143", event.Payload["task_key"])
		require.Equal(t, "dev", event.Payload["target_team"])
		found = true
	}
	require.True(t, found, "a routed user input records its decision")
}

func TestTaskSummaryNotifiesSubscribedTeam(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "default", Of: []string{"dev"}, Events: []string{"done"}, Mode: "summary"},
	}
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-task-notify", types.SessionIdle)
	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)

	_, err := rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "继续 repoA-143"})
	require.NoError(t, err)

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, box, 1)
	var msg types.MailboxMessage
	for _, item := range box {
		msg = item
	}
	require.Equal(t, mailboxKindResult, msg.Kind)
	require.Equal(t, "default", msg.To.TeamID)
	summary, ok := msg.Payload["task_summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "done", summary["status"])

	// A second result for the same task while the first wake is still pending
	// must not queue another message.
	_, err = rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "继续 repoA-143 再看下"})
	require.NoError(t, err)
	box, err = rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, box, 1, "a pending summary already covers this task")
}

func publishedRecordNames(t *testing.T, rt *Runtime, sessionID string) []string {
	t.Helper()
	events, err := rt.replayFlowEvents(context.Background(), sessionID)
	require.NoError(t, err)
	names := make([]string, 0)
	for _, event := range events {
		if event.Type != types.EventSharedRecordPublished {
			continue
		}
		switch record := event.Payload["record"].(type) {
		case types.SharedRecord:
			names = append(names, record.Name)
		case map[string]any:
			if name, ok := record["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

func newMultiTeamShortcutRuntime(t *testing.T) (*Runtime, *fakeTeamRuntime) {
	t.Helper()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.Teams["qa"] = types.FlowTeamBinding{
		ID:        "qa",
		TeamID:    "qa-team",
		Lifecycle: types.TeamLifecycleIsolated,
		Inputs:    types.InputSpec{UserMessage: true},
	}
	defs.Teams["qa-team"] = types.Team{ID: "qa-team"}
	defs.Flow.AllowUserTaskContinue = true
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	return rt, fake
}

func seedTaskInstance(t *testing.T, rt *Runtime, sessionID, teamID string, seq int, taskKey, awaiting string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamSessionCreated,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID(sessionID, teamID, seq),
		},
		Payload: map[string]any{"team_session": types.TeamSession{
			ID:            teamSessionID(sessionID, teamID, seq),
			FlowSessionID: sessionID,
			TeamID:        teamID,
			SessionSeq:    seq,
			Lifecycle:     types.TeamLifecycleIsolated,
			TaskKey:       taskKey,
			DispatchedBy:  &types.TeamSessionRef{TeamSessionID: sessionID},
			Status:        types.SessionIdle,
		}},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: sessionID,
			TeamSessionID: teamSessionID(sessionID, teamID, seq),
			TeamID:        teamID,
		},
		Payload: map[string]any{
			"stop_reason": string(types.StopEndTurn),
			"awaiting":    awaiting,
		},
	}))
}

// 同一个 task_key 被多个 team 实例共用时，不再直接放弃直达：优先等待用户的
// 实例，其次最近活跃的未关闭实例。
func TestTaskShortcutPicksOwnerWhenTeamInstancesShareTaskKey(t *testing.T) {
	rt, _ := newMultiTeamShortcutRuntime(t)
	ctx := context.Background()

	session := seedMailboxSession(t, rt, "fs-shared-key-latest", types.SessionIdle)
	seedTaskInstance(t, rt, session.ID, "dev", 1, "shared-task", "")
	seedTaskInstance(t, rt, session.ID, "qa", 2, "shared-task", "")
	in, ok := rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续 shared-task"})
	require.True(t, ok, "a shared task_key resolves instead of falling back to entry")
	require.Equal(t, "qa", in.Team, "the most recently active instance owns the task")
	require.Equal(t, "shared-task", in.TaskKey)

	// An instance waiting for the user outranks recency.
	session = seedMailboxSession(t, rt, "fs-shared-key-waiting", types.SessionIdle)
	seedTaskInstance(t, rt, session.ID, "dev", 1, "shared-task", string(types.AwaitingUser))
	seedTaskInstance(t, rt, session.ID, "qa", 2, "shared-task", "")
	in, ok = rt.resolveUserTaskShortcut(ctx, session.ID, types.UserInput{Text: "继续 shared-task"})
	require.True(t, ok)
	require.Equal(t, "dev", in.Team, "the instance waiting for the user is the owner")
}

// 订阅不再只对“用户直派任务”生效：Team 工具派发的 isolated 任务结束也会发布
// TaskSummary 并通知观察者（非 activator）。
func TestDispatchedTaskSummaryNotifiesObserver(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "default", Of: []string{"dev"}, Events: []string{"done"}, Mode: "summary"},
	}
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-dispatch-notify", types.SessionIdle)

	require.Equal(t, "done", dispatchTask(t, rt, session.ID, "repoA-143", "fs:default").Status)

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	var found *types.MailboxMessage
	for _, item := range box {
		msg := item
		if msg.Kind == mailboxKindResult && msg.To.TeamID == "default" {
			found = &msg
		}
	}
	require.NotNil(t, found, "the subscribed observer is notified for a dispatched task")
	summary, ok := found.Payload["task_summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "done", summary["status"])
	require.Equal(t, "repoA-143", summary["task_key"])
}

// 默认的 activator 本来就会收到 Team 工具结果，不再重复收摘要通知。
func TestDispatchedTaskSummarySkipsActivator(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "default", Of: []string{"dev"}, Events: []string{"done"}, Mode: "summary"},
	}
	fake := &fakeTeamRuntime{}
	rt := newTestRuntime(defs, fake, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-dispatch-notify-activator", types.SessionIdle)

	_, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		TeamID:        "dev",
		TaskKey:       "repoA-143",
		CallerTeam:    "default",
		DispatchedBy:  &types.TeamSessionRef{TeamSessionID: "fs:default"},
	})
	require.NoError(t, err)

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Empty(t, box, "the activator already receives the dispatch outcome")
}

type failingDevRuntime struct{}

func (*failingDevRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	req.TeamTurn.StopReason = types.StopFailed
	return types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: "boom",
		Error: "boom",
		Next:  &types.Route{Action: types.NextFail},
	}, nil
}

// 失败的派发任务同样发布 TaskSummary 并按 failed 事件通知观察者。
func TestDispatchedTaskFailureSummaryNotifiesObserver(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "default", Of: []string{"dev"}, Events: []string{"failed"}, Mode: "summary"},
	}
	rt := newTestRuntime(defs, &failingDevRuntime{}, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-dispatch-notify-fail", types.SessionIdle)

	outcome := dispatchTask(t, rt, session.ID, "repoA-143", "fs:default")
	require.Equal(t, "failed", outcome.Status)

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	var found *types.MailboxMessage
	for _, item := range box {
		msg := item
		if msg.Kind == mailboxKindResult && msg.To.TeamID == "default" {
			found = &msg
		}
	}
	require.NotNil(t, found, "the subscribed observer is notified for a failed dispatched task")
	summary, ok := found.Payload["task_summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "failed", summary["status"])
}

// 无工具调用的失败：调用方拿到 failed + handle，订阅者收到 failed 摘要（不能先发 done）。
func TestNoToolCallFailurePublishesFailedSummaryAndHandle(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Teams["obs"] = types.FlowTeamBinding{ID: "obs", TeamID: "obs-team"}
	defs.Teams["obs-team"] = types.Team{ID: "obs-team"}
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "obs", Of: []string{"dev"}, Events: []string{"failed"}, Mode: "summary"},
	}
	rt := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-no-tool-fail", types.SessionIdle)

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID, TeamID: "dev", TaskKey: "repoA-143",
		CallerTeam:   "default",
		DispatchedBy: &types.TeamSessionRef{TeamSessionID: "fs:default"},
	})
	require.NoError(t, err)
	require.Equal(t, "failed", outcome.Status)
	require.Equal(t, "repoA-143", outcome.TaskKey, "failure keeps the handle")
	require.NotEmpty(t, outcome.TeamSessionID, "failure keeps the team session id")

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	var found *types.MailboxMessage
	for _, item := range box {
		msg := item
		if msg.Kind == mailboxKindResult && msg.To.TeamID == "obs" {
			found = &msg
		}
	}
	require.NotNil(t, found, "the failed subscriber is notified")
	summary, ok := found.Payload["task_summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "failed", summary["status"], "a failed call must not report done")
}

// 重启中断在途任务：恢复路径也要补发 failed 的 TaskSummary 并通知订阅者。
func TestRecoveredInterruptedTaskPublishesFailedSummary(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := isolatedDefinitions()
	defs.Flow.AllowUserTaskContinue = true
	defs.Flow.Teams["obs"] = types.FlowTeamBinding{ID: "obs", TeamID: "obs-team"}
	defs.Teams["obs-team"] = types.Team{ID: "obs-team"}
	defs.Flow.Subscriptions = []types.FlowSubscription{
		{Subscriber: "obs", Of: []string{"dev"}, Events: []string{"failed"}, Mode: "summary"},
	}
	rt := newTestRuntime(defs, &fakeTeamRuntime{}, writer, nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-recovered-fail", types.SessionIdle)
	now := time.Now().UTC()
	rt.publishInterruptedFailureSummary(ctx, session, &types.ToolTask{
		ID:            "tt-interrupted",
		FlowSessionID: session.ID,
		Status:        types.ToolTaskFailed,
		Error:         agent.InterruptedByRestartError,
		CreatedAt:     now.Add(-time.Minute),
		FinishedAt:    &now,
		Arguments: map[string]any{
			"team_id": "dev", "task_key": "repoA-143", "caller_team": "default",
		},
	})

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	var found *types.MailboxMessage
	for _, item := range box {
		msg := item
		if msg.Kind == mailboxKindResult && msg.To.TeamID == "obs" {
			found = &msg
		}
	}
	require.NotNil(t, found, "recovered interruption notifies the failed subscriber")
	summary, ok := found.Payload["task_summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "failed", summary["status"])
	require.Equal(t, "repoA-143", summary["task_key"])
}

// 失败的回合摘要要给出真正的失败原因：completed sibling 的 reply（例如 allow_failure
// 命令的 "skipped"）不能盖过 turn error。
func TestTaskSummaryFailurePrefersTurnErrorOverSiblingReply(t *testing.T) {
	rt, _ := newTaskShortcutRuntime(t, true)
	execution := teamExecution{
		session: types.TeamSession{
			ID:        "fs-1:coding:1",
			TeamID:    "coding",
			Lifecycle: types.TeamLifecycleIsolated,
			TaskKey:   "k-1",
		},
		result: types.TeamTurnResult{
			Turn:  types.TeamTurn{ID: "tt-1", TeamID: "coding", StopReason: types.StopFailed},
			Reply: "CI_WATCH skipped: dispatch param run_id is empty",
			Error: `call "slot" failed: exit status 2`,
		},
	}

	summary := rt.taskSummaryRecord(types.FlowTurn{ID: "ft-1", FlowSessionID: "fs-1"}, execution)
	require.NotNil(t, summary)
	require.Equal(t, "failed", summary.Data["status"])
	require.Contains(t, summary.Data["summary"], `call "slot" failed: exit status 2`)
	require.NotContains(t, summary.Data["summary"], "CI_WATCH")
	require.Contains(t, summary.Summary, "failed")
	require.Contains(t, summary.Summary, "slot")
}
