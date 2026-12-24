package flow

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TestSubmitInputSteersRunningTurn is the case the feature exists for: a message
// that arrives while this process is running a turn is handed to that turn
// instead of waiting behind it.
func TestSubmitInputSteersRunningTurn(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-steer", types.SessionRunning)

	_, clear := rt.markTurnRunning(context.Background(), session.ID)
	defer clear()

	result, err := rt.SubmitInput(context.Background(), session.ID, "换个方向：先看 b.go", nil)
	require.NoError(t, err)
	require.True(t, result.Steered, "a running turn should take the message")
	require.Contains(t, result.Reply, "已插入当前轮次")

	source := rt.steeringSource(context.Background(), session, "ft-steer")
	require.NotNil(t, source)
	inputs := source()
	require.Len(t, inputs, 1, "the running turn reads exactly the queued message")
	require.Equal(t, "换个方向：先看 b.go", contextBlockTextOf(inputs[0].Blocks),
		"a text-only message still has to carry its text into the turn")
	require.Empty(t, source(), "the inbox is drained once, not replayed every round")

	delivered := false
	box, loadErr := rt.loadMailbox(context.Background(), session.ID)
	require.NoError(t, loadErr)
	for _, msg := range box {
		if msg.Kind != mailboxKindUser {
			continue
		}
		require.Equal(t, types.MailboxDelivered, msg.Status,
			"the stored copy is closed out, so the end-of-turn drain cannot run it twice")
		delivered = true
	}
	require.True(t, delivered)
}

// TestSubmitInputDoesNotSteerIntoRelayTurn: a turn whose reply is already owed
// to a dispatched Team's result must not take a message that arrives mid-flight.
// The new request would replace the conclusion that turn exists to deliver; it
// waits in the mailbox and runs as its own turn.
func TestSubmitInputDoesNotSteerIntoRelayTurn(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-relay-steer", types.SessionRunning)

	_, clear := rt.markTurnRunningFor(context.Background(), session.ID, "", turnOriginTool)
	defer clear()

	result, err := rt.SubmitInput(context.Background(), session.ID, "新问题：看下 b.go", nil)
	require.NoError(t, err)
	require.False(t, result.Steered, "结果回流回合不接插话")
	require.True(t, result.Queued, "消息留在邮箱里等这一轮结束再跑")

	source := rt.steeringSource(context.Background(), session, "ft-relay")
	require.Empty(t, source(), "结果回流回合的 inbox 不接收消息")
}

// TestSubmitInputFallsBackToQueueingWithoutInbox covers the race: the turn ended
// between the busy check and the hand-off. The message must stay queued rather
// than be reported as steered and then never read.
func TestSubmitInputFallsBackToQueueingWithoutInbox(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-noinbox", types.SessionIdle)

	result, err := rt.SubmitInput(context.Background(), session.ID, "插话", nil)
	require.NoError(t, err)
	require.False(t, result.Steered, "no live turn, nothing to steer into")
	require.True(t, result.Queued, "it is still accepted and stored")
}

// quietTempDir is a temporary directory that is not removed while something is
// still writing to it.
//
// Accepting input hands the queue to a background drain, which runs the turn and
// writes its events after the test body has returned. Removing the directory at
// that moment fails the run with "directory not empty" — the drain may not even
// have started when the test ends, so waiting on its lock is not enough.
func quietTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "flow-test-")
	require.NoError(t, err)
	t.Cleanup(func() {
		waitForQuietDir(t, dir)
		require.NoError(t, os.RemoveAll(dir))
	})
	return dir
}

// waitForQuietDir waits until the tree under dir has stopped changing.
func waitForQuietDir(t *testing.T, dir string) {
	t.Helper()
	last, stable := int64(-1), 0
	for attempt := 0; attempt < 250; attempt++ {
		size := dirTreeSize(dir)
		if size == last {
			stable++
			if stable >= 5 {
				return
			}
		} else {
			stable = 0
		}
		last = size
		time.Sleep(20 * time.Millisecond)
	}
}

func dirTreeSize(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

// TestCancelClearsTheSteeringInbox: after Cancel the turn is over, so a message
// must not be handed to an inbox nobody reads.
func TestCancelClearsTheSteeringInbox(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-cancel", types.SessionRunning)

	_, clear := rt.markTurnRunning(context.Background(), session.ID)
	require.NotNil(t, rt.steeringInbox(session.ID))
	clear()
	require.Nil(t, rt.steeringInbox(session.ID),
		"the inbox lives exactly as long as the turn that publishes it")
}
