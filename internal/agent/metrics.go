package agent

// Metric names this package publishes, in the same shape as flow/metrics.go:
// constants so a dashboard and the code cannot drift apart.
const (
	// Contiguous read-only tool segments run concurrently and every serial
	// tool call is a barrier that runs alone in its batch.
	metricToolBatchParallelSegments = "tool_batch_parallel_segments_total"
	metricToolBatchSerialBarriers   = "tool_batch_serial_barriers_total"
	metricTaskSessionQueueWaitMS    = "task_session_queue_wait_ms_total"
)
