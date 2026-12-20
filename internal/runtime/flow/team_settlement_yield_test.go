package flow

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// 结算等待期间新到的排队任务必须能把槽位接走：等待开始后才来的用户中途
// 指令不能被整条下游链挡到结束。
func TestAwaitTeamSettlementYieldsToQueuedTask(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{},
		storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t))), nil)
	rt.SetTaskStore(&memoryTaskStore{tasks: []types.ToolTask{{
		ID:            "task-callee-1",
		FlowSessionID: "fs-yield-wait",
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		Arguments:     map[string]any{"caller_team": "dev", "call_id": "c1"},
	}}})
	session := seedMailboxSession(t, rt, "fs-yield-wait", types.SessionIdle)

	var attempts int32
	ctx := agent.WithInstanceSlotYielder(context.Background(), func() bool {
		// First call: wait started with an empty queue. Second: a queued task arrived.
		return atomic.AddInt32(&attempts, 1) >= 2
	})
	done := make(chan *types.TeamCallOutcome, 1)
	go func() { done <- rt.awaitTeamSettlement(ctx, session.ID, "dev") }()

	select {
	case outcome := <-done:
		require.NotNil(t, outcome)
		require.Equal(t, "dispatched", outcome.Status, "a yielded wait hands back the receipt, not a settled conclusion")
	case <-time.After(3 * time.Second):
		t.Fatal("settlement wait did not yield to a queued task")
	}
}
