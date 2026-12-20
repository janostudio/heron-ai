package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serialProbe records how many tasks of one Team ran at the same time.
type serialProbe struct {
	mu        sync.Mutex
	active    int
	maxActive int
	finished  []string
	duration  time.Duration
}

func (p *serialProbe) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	p.mu.Lock()
	p.active++
	if p.active > p.maxActive {
		p.maxActive = p.active
	}
	p.mu.Unlock()

	time.Sleep(p.duration)

	p.mu.Lock()
	p.active--
	if id, _ := args["task_id"].(string); id != "" {
		p.finished = append(p.finished, id)
	}
	p.mu.Unlock()
	return &types.ToolResult{Success: true, Content: "ok"}, nil
}

func (p *serialProbe) peak() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxActive
}

// TestAsyncExecutorSerializesOneTeamInstance covers the queue a shared Team
// needs: a second task for the same instance waits instead of failing, runs
// after the first, and both finish.
//
// The failure this guards is a refusal. "team X is already running" arriving as
// a failed task tells the caller the work did not happen, when the only thing
// that happened is that it had to wait.
func TestAsyncExecutorSerializesOneTeamInstance(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	probe := &serialProbe{duration: 60 * time.Millisecond}
	async := NewAsyncToolExecutor(store, probe)

	for _, id := range []string{"task-1", "task-2"} {
		require.NoError(t, async.Start(context.Background(), types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_queue",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments:     map[string]any{"team_id": "worker", "task_id": id},
		}))
	}

	require.Eventually(t, func() bool {
		done := 0
		for _, id := range []string{"task-1", "task-2"} {
			task, err := store.Load(context.Background(), id)
			if err == nil && task.Status == types.ToolTaskCompleted {
				done++
			}
		}
		return done == 2
	}, 5*time.Second, 20*time.Millisecond, "both queued tasks must finish")

	assert.Equal(t, 1, probe.peak(), "one Team instance runs one task at a time")
}

// TestAsyncExecutorRunsIsolatedKeysConcurrently covers the other half: two
// task_key values are two instances of an isolated Team, so they must not wait
// for each other.
func TestAsyncExecutorRunsIsolatedKeysConcurrently(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	probe := &gateProbe{started: make(chan string, 2), release: make(chan struct{})}
	async := NewAsyncToolExecutor(store, probe)

	for _, id := range []string{"task-a", "task-b"} {
		require.NoError(t, async.Start(context.Background(), types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_parallel",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments: map[string]any{
				"team_id": "probe", "task_key": id, "task_id": id,
				"lifecycle": string(types.TeamLifecycleIsolated),
			},
		}))
	}
	// Both tasks must reach the probe before either is released: waiting on
	// wall-clock sleeps made this test fail whenever a loaded runner started
	// the second goroutine late.
	for i := 0; i < 2; i++ {
		select {
		case <-probe.started:
		case <-time.After(5 * time.Second):
			t.Fatal("both isolated tasks must start without waiting for each other")
		}
	}
	close(probe.release)

	require.Eventually(t, func() bool {
		done := 0
		for _, id := range []string{"task-a", "task-b"} {
			task, err := store.Load(context.Background(), id)
			if err == nil && task.Status == types.ToolTaskCompleted {
				done++
			}
		}
		return done == 2
	}, 5*time.Second, 20*time.Millisecond, "both isolated instances must finish")

	assert.Equal(t, 2, probe.peak(), "distinct task_key values are distinct instances")
}

// gateProbe holds every task until the test releases it, so concurrency is
// observed by arrival instead of by sleeping.
type gateProbe struct {
	mu        sync.Mutex
	active    int
	maxActive int
	started   chan string
	release   chan struct{}
}

func (p *gateProbe) Execute(_ context.Context, _ string, args map[string]any) (*types.ToolResult, error) {
	p.mu.Lock()
	p.active++
	if p.active > p.maxActive {
		p.maxActive = p.active
	}
	p.mu.Unlock()
	if id, _ := args["task_id"].(string); id != "" {
		p.started <- id
	}
	<-p.release
	p.mu.Lock()
	p.active--
	p.mu.Unlock()
	return &types.ToolResult{Success: true, Content: "ok"}, nil
}

func (p *gateProbe) peak() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxActive
}

// TestAsyncExecutorSerializesSharedTeamWithDistinctTaskKeys covers the
// regression that made two dispatches collide: a model sent a different
// task_key to a shared Team, the queue read the two keys as two instances and
// started both, and the second was then refused by the single execution slot
// behind them — the caller was told its task failed, when the only thing that
// happened is that it had to wait.
//
// A shared Team has one instance per session no matter what the caller wrote
// in task_key, so the queue must serialize on the Team alone.
func TestAsyncExecutorSerializesSharedTeamWithDistinctTaskKeys(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	probe := &serialProbe{duration: 60 * time.Millisecond}
	async := NewAsyncToolExecutor(store, probe)

	for _, id := range []string{"task-x", "task-y"} {
		require.NoError(t, async.Start(context.Background(), types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_shared",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments: map[string]any{
				"team_id": "worker", "task_key": id, "task_id": id,
				"lifecycle": string(types.TeamLifecycleShared),
			},
		}))
	}

	require.Eventually(t, func() bool {
		done := 0
		for _, id := range []string{"task-x", "task-y"} {
			task, err := store.Load(context.Background(), id)
			if err == nil && task.Status == types.ToolTaskCompleted {
				done++
			}
		}
		return done == 2
	}, 5*time.Second, 20*time.Millisecond, "both shared tasks must finish, one after the other")

	assert.Equal(t, 1, probe.peak(), "a shared Team runs one task at a time however the caller keyed it")
}

// TestAsyncExecutorRunsDifferentTeamsConcurrently guards the boundary: two
// callees under the same caller must not share a slot.
func TestAsyncExecutorRunsDifferentTeamsConcurrently(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	store := NewFileToolTaskStore(files)
	probe := &serialProbe{duration: 120 * time.Millisecond}
	async := NewAsyncToolExecutor(store, probe)

	for id, team := range map[string]string{"task-x": "worker", "task-y": "worker-b"} {
		require.NoError(t, async.Start(context.Background(), types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_two_teams",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments:     map[string]any{"team_id": team, "task_id": id},
		}))
	}

	require.Eventually(t, func() bool {
		done := 0
		for _, id := range []string{"task-x", "task-y"} {
			task, err := store.Load(context.Background(), id)
			if err == nil && task.Status == types.ToolTaskCompleted {
				done++
			}
		}
		return done == 2
	}, 5*time.Second, 20*time.Millisecond)

	assert.Equal(t, 2, probe.peak(), "different callees run in parallel")
}

// yieldProbe blocks the first task until the test yields its instance slot and
// records which tasks actually started.
type yieldProbe struct {
	mu      sync.Mutex
	yielder InstanceSlotYielder
	started chan string
	release chan struct{}
}

func (p *yieldProbe) Execute(ctx context.Context, _ string, args map[string]any) (*types.ToolResult, error) {
	id, _ := args["task_id"].(string)
	p.mu.Lock()
	if p.yielder == nil {
		p.yielder = InstanceSlotYielderFromContext(ctx)
	}
	p.mu.Unlock()
	p.started <- id
	<-p.release
	return &types.ToolResult{Success: true, Content: "ok"}, nil
}

func (p *yieldProbe) takeYielder() InstanceSlotYielder {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.yielder
}

// A task waiting for something other than the instance (a Team call settling
// its downstream) must hand its slot to the next queued task instead of holding
// the queue until the whole chain ends.
func TestAsyncExecutorYieldHandsSlotToQueuedTask(t *testing.T) {
	store := NewFileToolTaskStore(storage.NewFileStore(t.TempDir()))
	probe := &yieldProbe{started: make(chan string, 4), release: make(chan struct{})}
	async := NewAsyncToolExecutor(store, probe)

	task := func(id string) types.ToolTask {
		return types.ToolTask{
			ID:            id,
			FlowSessionID: "fs_yield",
			TeamID:        "frontdesk",
			ToolCallID:    "call-" + id,
			ToolName:      "TeamRun",
			Arguments:     map[string]any{"team_id": "worker", "task_id": id},
		}
	}
	require.NoError(t, async.Start(context.Background(), task("task-1")))
	select {
	case got := <-probe.started:
		require.Equal(t, "task-1", got)
	case <-time.After(5 * time.Second):
		t.Fatal("first task did not start")
	}

	require.NoError(t, async.Start(context.Background(), task("task-2")))
	yield := probe.takeYielder()
	require.NotNil(t, yield)
	require.True(t, yield(), "a queued task is waiting for this instance slot")

	select {
	case got := <-probe.started:
		require.Equal(t, "task-2", got, "the queued task runs while task-1 is still settling")
	case <-time.After(5 * time.Second):
		t.Fatal("queued task did not start after the slot was yielded")
	}
	close(probe.release)

	require.Eventually(t, func() bool {
		a, errA := store.Load(context.Background(), "task-1")
		b, errB := store.Load(context.Background(), "task-2")
		return errA == nil && errB == nil &&
			a.Status == types.ToolTaskCompleted && b.Status == types.ToolTaskCompleted
	}, 5*time.Second, 20*time.Millisecond, "both tasks must finish")
}
