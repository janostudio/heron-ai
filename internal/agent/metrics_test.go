package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// A batch of [Read, Read, Write, Read] counts one parallel read-only segment,
// one serial barrier, then another parallel segment.
func TestToolBatchCountsParallelSegmentsAndSerialBarriers(t *testing.T) {
	metrics.Reset()
	mock := &batchToolMock{
		classes: map[string]types.ToolExecutionSpec{
			"ReadA": {Class: types.ToolReadOnly},
			"ReadB": {Class: types.ToolReadOnly},
			"Write": {Class: types.ToolSerial},
		},
	}
	executor := NewToolBatchExecutor(mock, 2, true)
	executor.Execute(context.Background(), []types.ToolCall{
		{ID: "1", Name: "ReadA"},
		{ID: "2", Name: "ReadB"},
		{ID: "3", Name: "Write"},
		{ID: "4", Name: "ReadA"},
	})

	require.Equal(t, int64(2), metrics.Value("tool_batch_parallel_segments_total"))
	require.Equal(t, int64(1), metrics.Value("tool_batch_serial_barriers_total"))
	rendered := metrics.Render()
	require.Contains(t, rendered, "# TYPE heron_tool_batch_parallel_segments_total counter\n")
	require.Contains(t, rendered, "# TYPE heron_tool_batch_serial_barriers_total counter\n")
}

// A fully serial batch has no parallel segment and counts one barrier per call.
func TestToolBatchAllSerialCountsOnlyBarriers(t *testing.T) {
	metrics.Reset()
	mock := &batchToolMock{
		classes: map[string]types.ToolExecutionSpec{
			"Write": {Class: types.ToolSerial},
		},
	}
	executor := NewToolBatchExecutor(mock, 2, true)
	executor.Execute(context.Background(), []types.ToolCall{
		{ID: "1", Name: "Write"},
		{ID: "2", Name: "Write"},
	})

	require.Equal(t, int64(0), metrics.Value("tool_batch_parallel_segments_total"))
	require.Equal(t, int64(2), metrics.Value("tool_batch_serial_barriers_total"))
}

// A task queued behind a running task of the same Team instance accumulates
// task_session_queue_wait_ms_total when it finally runs.
func TestAsyncExecutorQueueWaitIsRecorded(t *testing.T) {
	metrics.Reset()
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	probe := &serialProbe{duration: 40 * time.Millisecond}
	async := NewAsyncToolExecutor(store, probe)

	for _, id := range []string{"task-1", "task-2"} {
		require.NoError(t, async.Start(context.Background(), types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_queue_metric",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments:     map[string]any{"team_id": "worker", "task_id": id},
		}))
	}

	require.Eventually(t, func() bool {
		return metrics.Value("task_session_queue_wait_ms_total") > 0
	}, 5*time.Second, 10*time.Millisecond, "the queued task's wait must be recorded when it starts")
	require.Contains(t, metrics.Render(), "heron_task_session_queue_wait_ms_total")
}
