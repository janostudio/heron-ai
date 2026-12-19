package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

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
