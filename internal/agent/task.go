package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/slotyield"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ErrToolTaskNotFound is the store's "no such task" signal. It is defined in
// pkg/types so the flow runtime can tell a missing task (which makes a parked
// session unrecoverable) apart from a read error (which does not).
var ErrToolTaskNotFound = types.ErrToolTaskNotFound

type FileToolTaskStore struct {
	files   storage.FileStore
	mu      sync.Mutex
	subs    map[string]map[int]chan types.ToolTask
	nextSub int
}

func NewFileToolTaskStore(files storage.FileStore) *FileToolTaskStore {
	return &FileToolTaskStore{files: files, subs: make(map[string]map[int]chan types.ToolTask)}
}

func (s *FileToolTaskStore) Save(ctx context.Context, task types.ToolTask) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if s == nil || s.files == nil {
		return errors.New("tool task store is not configured")
	}
	if err := storage.ValidateArtifactName("tool task id", task.ID); err != nil {
		return errors.New("tool task id is required")
	}
	dir, err := storage.SessionArtifactDir(task.FlowSessionID, "tool-tasks")
	if err != nil {
		return fmt.Errorf("tool task session: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(task, "", "  ")
	if err != nil {
		return err
	}
	if err := s.files.Write(filepath.Join(dir, task.ID+".json"), data); err != nil {
		return err
	}
	s.publishLocked(task)
	return nil
}

func (s *FileToolTaskStore) Load(ctx context.Context, id string) (*types.ToolTask, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if s == nil || s.files == nil {
		return nil, errors.New("tool task store is not configured")
	}
	if err := storage.ValidateArtifactName("tool task id", id); err != nil {
		return nil, errors.New("tool task id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(id)
}

func (s *FileToolTaskStore) List(ctx context.Context) ([]types.ToolTask, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if s == nil || s.files == nil {
		return nil, errors.New("tool task store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tasks, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		return tasks[i].UpdatedAt.Before(tasks[j].UpdatedAt)
	})
	return tasks, nil
}

func (s *FileToolTaskStore) Delete(ctx context.Context, id string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if s == nil || s.files == nil {
		return errors.New("tool task store is not configured")
	}
	if err := storage.ValidateArtifactName("tool task id", id); err != nil {
		return errors.New("tool task id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.findPathLocked(id)
	if errors.Is(err, ErrToolTaskNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.files.Delete(path)
}

// findPathLocked locates a task by id across session trees. Task ids do not
// carry the flow session id, so the lookup walks the session directories.
func (s *FileToolTaskStore) findPathLocked(id string) (string, error) {
	sessions, err := s.files.List(".agents/data/sessions")
	if err != nil {
		return "", err
	}
	for _, sessionID := range sessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			continue
		}
		path := filepath.Join(".agents/data/sessions", sessionID, "tool-tasks", id+".json")
		if s.files.Exists(path) {
			return path, nil
		}
	}
	return "", ErrToolTaskNotFound
}

func (s *FileToolTaskStore) listLocked() ([]types.ToolTask, error) {
	sessions, err := s.files.List(".agents/data/sessions")
	if err != nil {
		return nil, err
	}
	tasks := make([]types.ToolTask, 0, 8)
	for _, sessionID := range sessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			continue
		}
		dir := filepath.Join(".agents/data/sessions", sessionID, "tool-tasks")
		names, listErr := s.files.List(dir)
		if listErr != nil {
			return nil, listErr
		}
		for _, name := range names {
			if filepath.Ext(name) != ".json" {
				continue
			}
			data, readErr := s.files.Read(filepath.Join(dir, name))
			if readErr != nil {
				continue
			}
			var task types.ToolTask
			if err := json.Unmarshal(data, &task); err != nil {
				return nil, err
			}
			tasks = append(tasks, task)
		}
	}
	return tasks, nil
}

func (s *FileToolTaskStore) Subscribe(ctx context.Context, id string) (<-chan types.ToolTask, error) {
	if s == nil || s.files == nil {
		return nil, errors.New("tool task store is not configured")
	}
	if id == "" {
		return nil, errors.New("tool task id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	task, err := s.loadLocked(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.nextSub++
	subID := s.nextSub
	ch := make(chan types.ToolTask, 32)
	if s.subs[id] == nil {
		s.subs[id] = make(map[int]chan types.ToolTask)
	}
	s.subs[id][subID] = ch
	ch <- *task
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		s.mu.Lock()
		if subscribers := s.subs[id]; subscribers != nil {
			if current, ok := subscribers[subID]; ok {
				delete(subscribers, subID)
				close(current)
			}
			if len(subscribers) == 0 {
				delete(s.subs, id)
			}
		}
		s.mu.Unlock()
	}()
	return ch, nil
}

func (s *FileToolTaskStore) UpdateProgress(ctx context.Context, id string, progress float64, message string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if s == nil || s.files == nil {
		return errors.New("tool task store is not configured")
	}
	if id == "" {
		return errors.New("tool task id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.loadLocked(id)
	if err != nil {
		return err
	}
	if task.Status == types.ToolTaskCompleted ||
		task.Status == types.ToolTaskFailed ||
		task.Status == types.ToolTaskCancelled {
		return nil
	}
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	task.Progress = progress
	task.Message = message
	task.UpdatedAt = time.Now().UTC()
	return s.saveLocked(*task)
}

func (s *FileToolTaskStore) loadLocked(id string) (*types.ToolTask, error) {
	path, err := s.findPathLocked(id)
	if err != nil {
		return nil, err
	}
	data, err := s.files.Read(path)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrToolTaskNotFound
		}
		return nil, err
	}
	var task types.ToolTask
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

func (s *FileToolTaskStore) saveLocked(task types.ToolTask) error {
	data, err := json.MarshalIndent(task, "", "  ")
	if err != nil {
		return err
	}
	dir, err := storage.SessionArtifactDir(task.FlowSessionID, "tool-tasks")
	if err != nil {
		return err
	}
	if err := s.files.Write(filepath.Join(dir, task.ID+".json"), data); err != nil {
		return err
	}
	s.publishLocked(task)
	return nil
}

func (s *FileToolTaskStore) publishLocked(task types.ToolTask) {
	for subID, ch := range s.subs[task.ID] {
		select {
		case ch <- task:
		default:
			// A slow subscriber can reconnect and read the durable current
			// value. Do not let progress reporting block the worker.
			delete(s.subs[task.ID], subID)
			close(ch)
		}
	}
	if len(s.subs[task.ID]) == 0 {
		delete(s.subs, task.ID)
	}
}

type AsyncToolExecutor struct {
	tasks    types.ToolTaskStore
	executor ToolExecutor
	mu       sync.Mutex
	running  map[string]context.CancelFunc
	starting map[string]bool
	notified map[string]bool
	onDone   func(context.Context, types.ToolTask)
	// instanceBusy and instanceQueue serialize work per Team instance: the task
	// holding instanceBusy is the one executing, the rest wait in FIFO order.
	//
	// Why here and not in the dispatcher: a shared Team is one execution unit,
	// so a second task for it is not an error, it is work that has to wait. The
	// dispatcher refuses it because it cannot park it; the queue can. An isolated
	// Team keys each task separately, so its tasks never meet in this map and
	// still run concurrently.
	instanceBusy  map[string]string
	instanceQueue map[string][]types.ToolTask
	// queuedAt records when each queued task entered the instance queue, so
	// the wait it spent there can be measured once it starts running.
	queuedAt map[string]time.Time
}

// instanceKeyOf names the execution slot a task occupies. Empty means "no
// slot": a task that is not a Team dispatch runs without serialization.
//
// An isolated Team addresses instances by task_key, so two keys are two slots.
// A shared Team has no key and shares one — including when the caller set a
// task_key anyway. The key alone cannot say which case it is: a model that
// sends task_key to a shared Team is not asking for a second instance, it is
// asking for the same one. Splitting the slot there let two dispatches both
// start, and the second was then refused by the instance it had just been
// allowed to run alongside.
func instanceKeyOf(task types.ToolTask) string {
	// Only a Team dispatch occupies an instance. Arguments["team_id"] names the
	// callee and is what the dispatcher wrote; TeamID on the task is the caller,
	// kept for provenance. Spawn, Collect and ordinary tools carry no team_id and
	// must not be serialized — running two children at once is their point.
	//
	// Keying on the caller would also serialize two different callees the same
	// caller dispatched to, which are meant to run in parallel.
	teamID, _ := task.Arguments["team_id"].(string)
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return ""
	}
	key := task.FlowSessionID + "\x00" + teamID
	lifecycle, _ := task.Arguments["lifecycle"].(string)
	if strings.TrimSpace(lifecycle) != string(types.TeamLifecycleIsolated) {
		return key
	}
	if taskKey, _ := task.Arguments["task_key"].(string); strings.TrimSpace(taskKey) != "" {
		key += "\x00" + strings.TrimSpace(taskKey)
	}
	return key
}

// ProgressToolExecutor is an optional extension for Tools that can report
// meaningful intermediate progress. Ordinary Tools continue to use Execute.
type ProgressToolExecutor interface {
	ExecuteWithProgress(
		ctx context.Context,
		name string,
		args map[string]any,
		report func(progress float64, message string),
	) (*types.ToolResult, error)
}

func (e *AsyncToolExecutor) TaskStore() types.ToolTaskStore {
	if e == nil {
		return nil
	}
	return e.tasks
}

func (e *AsyncToolExecutor) SetCompletionHandler(handler func(context.Context, types.ToolTask)) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.onDone = handler
	e.mu.Unlock()
}

func (e *AsyncToolExecutor) Subscribe(ctx context.Context, id string) (<-chan types.ToolTask, error) {
	if e == nil || e.tasks == nil {
		return nil, errors.New("async tool executor is not configured")
	}
	subscriber, ok := e.tasks.(types.ToolTaskSubscriber)
	if !ok {
		return nil, errors.New("tool task store does not support subscriptions")
	}
	return subscriber.Subscribe(ctx, id)
}

func (e *AsyncToolExecutor) UpdateProgress(ctx context.Context, id string, progress float64, message string) error {
	if e == nil || e.tasks == nil {
		return errors.New("async tool executor is not configured")
	}
	updater, ok := e.tasks.(types.ToolTaskProgressUpdater)
	if !ok {
		return errors.New("tool task store does not support progress updates")
	}
	return updater.UpdateProgress(ctx, id, progress, message)
}

type DurableToolTaskRunner interface {
	Start(ctx context.Context, task types.ToolTask) error
	Load(ctx context.Context, id string) (*types.ToolTask, error)
	Recover(ctx context.Context) error
}

type toolExecutionInspector interface {
	ExecutionSpec(name string) types.ToolExecutionSpec
}

func NewAsyncToolExecutor(tasks types.ToolTaskStore, executor ToolExecutor) *AsyncToolExecutor {
	return &AsyncToolExecutor{
		tasks:    tasks,
		executor: executor,
		running:  make(map[string]context.CancelFunc),
		starting: make(map[string]bool),
	}
}

func (e *AsyncToolExecutor) Start(ctx context.Context, task types.ToolTask) error {
	return e.start(ctx, task, false)
}

func (e *AsyncToolExecutor) start(ctx context.Context, task types.ToolTask, forceExisting bool) error {
	if e == nil || e.tasks == nil || e.executor == nil {
		return errors.New("async tool executor is not configured")
	}
	e.mu.Lock()
	if _, ok := e.running[task.ID]; ok {
		e.mu.Unlock()
		return nil
	}
	if e.starting[task.ID] {
		e.mu.Unlock()
		return nil
	}
	if task.ID == "" {
		task.ID = fmt.Sprintf("task-%d", time.Now().UTC().UnixNano())
	}
	if !task.RestartSafe {
		if inspector, ok := e.executor.(toolExecutionInspector); ok {
			task.RestartSafe = inspector.ExecutionSpec(task.ToolName).RestartSafe
		}
	}
	if _, ok := e.running[task.ID]; ok || e.starting[task.ID] {
		e.mu.Unlock()
		return nil
	}
	e.starting[task.ID] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.starting, task.ID)
		e.mu.Unlock()
	}()
	if existing, err := e.tasks.Load(ctx, task.ID); err == nil {
		if existing.Status == types.ToolTaskCompleted ||
			existing.Status == types.ToolTaskFailed ||
			existing.Status == types.ToolTaskCancelled {
			return nil
		}
		if !forceExisting && (existing.Status == types.ToolTaskQueued ||
			existing.Status == types.ToolTaskRunning) {
			// Durable task IDs are idempotency keys. A retry or recovery
			// request must observe the existing task rather than enqueue a
			// second execution with the same side effects.
			return nil
		}
		if forceExisting && existing.Status == types.ToolTaskRunning {
			// A running record left by a previous process is an execution
			// lease, not proof that a live worker still exists.
			task.Status = types.ToolTaskQueued
		}
		if task.CreatedAt.IsZero() {
			task.CreatedAt = existing.CreatedAt
		}
	}
	now := time.Now().UTC()
	task.Version = 1
	task.Status = types.ToolTaskQueued
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	task.OwnerPID = os.Getpid()
	task.OwnerHost, _ = os.Hostname()
	if err := e.tasks.Save(ctx, task); err != nil {
		return err
	}
	key := instanceKeyOf(task)
	e.mu.Lock()
	acquired := e.acquireInstanceLocked(key, task.ID)
	if !acquired {
		e.instanceQueue[key] = append(e.instanceQueue[key], task)
		if e.queuedAt == nil {
			e.queuedAt = make(map[string]time.Time)
		}
		e.queuedAt[task.ID] = time.Now()
	}
	e.mu.Unlock()
	if !acquired {
		// Stays queued, not failed: the caller gets a handle it can poll and the
		// task keeps its place. A refusal here is what made two dispatches to one
		// shared Team look like a conflict instead of a queue.
		logging.Info("tool task queued behind a running instance", map[string]any{
			"task_id":         task.ID,
			"flow_session_id": task.FlowSessionID,
			"team_id":         task.TeamID,
			"tool_name":       task.ToolName,
			"queued_behind":   e.instanceBusyOf(key),
		})
		return nil
	}
	go e.run(task)
	return nil
}

// acquireInstanceLocked takes the execution slot unless someone else holds it.
func (e *AsyncToolExecutor) acquireInstanceLocked(key, taskID string) bool {
	// Both maps are created on first use: an executor built before this queue
	// existed still works, and a nil map assignment would panic while the lock is
	// held — which reads as a hang, not a crash.
	if e.instanceBusy == nil {
		e.instanceBusy = make(map[string]string)
	}
	if e.instanceQueue == nil {
		e.instanceQueue = make(map[string][]types.ToolTask)
	}
	if key == "" {
		return true
	}
	if _, busy := e.instanceBusy[key]; busy {
		return false
	}
	e.instanceBusy[key] = taskID
	return true
}

// InstanceSlotYielder hands this task's instance slot to the next queued task
// while the current task is still running but no longer needs the instance.
// It reports whether another task took the slot.
type InstanceSlotYielder = slotyield.Yielder

// WithInstanceSlotYielder attaches a slot yielder to the execution context.
func WithInstanceSlotYielder(ctx context.Context, yielder InstanceSlotYielder) context.Context {
	return slotyield.With(ctx, yielder)
}

// InstanceSlotYielderFromContext returns the slot yielder for this task, if
// the tool runs under the async executor.
func InstanceSlotYielderFromContext(ctx context.Context) InstanceSlotYielder {
	return slotyield.From(ctx)
}

// yieldInstance hands the slot to the next queued task without ending this
// one. It is a no-op unless a task is actually waiting: an idle queue keeps
// the slot with the current task so the settlement wait is unchanged.
func (e *AsyncToolExecutor) yieldInstance(key, taskID string) bool {
	if key == "" {
		return false
	}
	e.mu.Lock()
	if e.instanceBusy[key] != taskID {
		e.mu.Unlock()
		return false
	}
	queue := e.instanceQueue[key]
	if len(queue) == 0 {
		e.mu.Unlock()
		return false
	}
	next := queue[0]
	if len(queue) == 1 {
		delete(e.instanceQueue, key)
	} else {
		e.instanceQueue[key] = queue[1:]
	}
	e.instanceBusy[key] = next.ID
	e.mu.Unlock()
	go e.run(next)
	return true
}

// instanceBusyOf reports who holds the slot, for the log line above.
func (e *AsyncToolExecutor) instanceBusyOf(key string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.instanceBusy[key]
}

// releaseInstance gives up the slot and returns the next task waiting for it.
func (e *AsyncToolExecutor) releaseInstance(key, taskID string) (types.ToolTask, bool) {
	if key == "" {
		return types.ToolTask{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.instanceBusy[key] != taskID {
		return types.ToolTask{}, false
	}
	queue := e.instanceQueue[key]
	if len(queue) == 0 {
		delete(e.instanceBusy, key)
		delete(e.instanceQueue, key)
		return types.ToolTask{}, false
	}
	next := queue[0]
	if len(queue) == 1 {
		delete(e.instanceQueue, key)
	} else {
		e.instanceQueue[key] = queue[1:]
	}
	e.instanceBusy[key] = next.ID
	return next, true
}

// takeQueueWait reports when taskID entered the instance queue and forgets
// that entry. A task that never queued has no entry and reports false.
func (e *AsyncToolExecutor) takeQueueWait(taskID string) (time.Time, bool) {
	if taskID == "" {
		return time.Time{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	queuedSince, ok := e.queuedAt[taskID]
	if ok {
		delete(e.queuedAt, taskID)
	}
	return queuedSince, ok
}

func (e *AsyncToolExecutor) Load(ctx context.Context, id string) (*types.ToolTask, error) {
	if e == nil || e.tasks == nil {
		return nil, errors.New("async tool executor is not configured")
	}
	return e.tasks.Load(ctx, id)
}

func (e *AsyncToolExecutor) List(ctx context.Context) ([]types.ToolTask, error) {
	if e == nil || e.tasks == nil {
		return nil, errors.New("async tool executor is not configured")
	}
	return e.tasks.List(ctx)
}

func (e *AsyncToolExecutor) run(task types.ToolTask) {
	ctx, cancel := context.WithCancel(context.Background())
	// The task may be done with its own round before it finishes (a Team call
	// settles by waiting for work it dispatched). Letting it hand the instance
	// slot to the next queued task stops an unrelated message from waiting for
	// the whole downstream chain.
	key := instanceKeyOf(task)
	ctx = WithInstanceSlotYielder(ctx, func() bool {
		return e.yieldInstance(key, task.ID)
	})
	if queuedSince, ok := e.takeQueueWait(task.ID); ok {
		metrics.Add(metricTaskSessionQueueWaitMS, time.Since(queuedSince).Milliseconds())
	}
	e.mu.Lock()
	delete(e.starting, task.ID)
	e.running[task.ID] = cancel
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.running, task.ID)
		e.mu.Unlock()
		// Hand the slot to the next task for this instance. Doing it here rather
		// than at the call site keeps the queue moving whatever ended the task:
		// completion, failure or cancellation.
		if next, ok := e.releaseInstance(instanceKeyOf(task), task.ID); ok {
			go e.run(next)
		}
	}()

	now := time.Now().UTC()
	if current, loadErr := e.tasks.Load(context.Background(), task.ID); loadErr == nil {
		if current.Status == types.ToolTaskCancelled {
			return
		}
		task.Progress = current.Progress
		task.Message = current.Message
	}
	task.Status = types.ToolTaskRunning
	task.StartedAt = &now
	task.UpdatedAt = now
	_ = e.tasks.Save(context.Background(), task)

	var result *types.ToolResult
	var err error
	if progressExecutor, ok := e.executor.(ProgressToolExecutor); ok {
		result, err = progressExecutor.ExecuteWithProgress(ctx, task.ToolName, task.Arguments,
			func(progress float64, message string) {
				_ = e.UpdateProgress(context.Background(), task.ID, progress, message)
			})
	} else {
		result, err = e.executor.Execute(ctx, task.ToolName, task.Arguments)
	}
	finished := time.Now().UTC()
	if current, loadErr := e.tasks.Load(context.Background(), task.ID); loadErr == nil {
		task.Progress = current.Progress
		task.Message = current.Message
		if current.Status == types.ToolTaskCancelled {
			task.Status = types.ToolTaskCancelled
			if task.Error == "" {
				task.Error = current.Error
			}
		}
	}
	if task.Status != types.ToolTaskCancelled {
		task.Progress = 1
	}
	task.FinishedAt = &finished
	task.UpdatedAt = finished
	if ctx.Err() != nil {
		task.Status = types.ToolTaskCancelled
		task.Error = ctx.Err().Error()
	} else if err != nil {
		task.Status = types.ToolTaskFailed
		task.Error = err.Error()
	} else {
		task.Status = types.ToolTaskCompleted
		task.Result = result
	}
	_ = e.tasks.Save(context.Background(), task)
	e.notifyDone(task)
}

func (e *AsyncToolExecutor) Cancel(ctx context.Context, id string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	cancel, ok := e.running[id]
	e.mu.Unlock()
	if ok {
		cancel()
		task, err := e.tasks.Load(ctx, id)
		if err != nil {
			return err
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			now := time.Now().UTC()
			task.Status = types.ToolTaskCancelled
			task.Error = "task cancelled"
			task.FinishedAt = &now
			task.UpdatedAt = now
			if err := e.tasks.Save(ctx, *task); err != nil {
				return err
			}
			e.notifyDone(*task)
		}
		return nil
	}
	task, err := e.tasks.Load(ctx, id)
	if err != nil {
		return err
	}
	if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
		now := time.Now().UTC()
		task.Status = types.ToolTaskCancelled
		task.Error = "task cancelled"
		task.FinishedAt = &now
		task.UpdatedAt = now
		if err := e.tasks.Save(ctx, *task); err != nil {
			return err
		}
		e.notifyDone(*task)
		return nil
	}
	return nil
}

// InterruptedByRestartError marks a durable task the previous process could
// not finish. Recovery leaves it failed; the activator has to retry.
const InterruptedByRestartError = "task was interrupted by process restart; explicit retry is required"

func (e *AsyncToolExecutor) notifyDone(task types.ToolTask) {
	if task.Status != types.ToolTaskCompleted &&
		task.Status != types.ToolTaskFailed &&
		task.Status != types.ToolTaskCancelled {
		return
	}
	e.mu.Lock()
	if e.notified == nil {
		e.notified = make(map[string]bool)
	}
	if e.notified[task.ID] {
		e.mu.Unlock()
		return
	}
	e.notified[task.ID] = true
	handler := e.onDone
	e.mu.Unlock()
	if handler != nil {
		go handler(context.Background(), task)
	}
}

func (e *AsyncToolExecutor) Recover(ctx context.Context) error {
	tasks, err := e.tasks.List(ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		// Another live process owns this task: its work is in flight there, not
		// an interruption this process may settle. Failing it here is how a
		// second process sharing the workspace kills a running server's Team
		// calls and triggers spurious retries.
		if taskOwnerAlive(task) {
			continue
		}
		if task.Status == types.ToolTaskRunning && !task.RestartSafe {
			now := time.Now().UTC()
			task.Status = types.ToolTaskFailed
			task.Error = InterruptedByRestartError
			task.FinishedAt = &now
			task.UpdatedAt = now
			if err := e.tasks.Save(ctx, task); err != nil {
				return err
			}
			e.notifyDone(task)
			continue
		}
		if err := e.start(ctx, task, true); err != nil {
			return err
		}
	}
	return nil
}

// taskOwnerAlive reports whether the process recorded on a task is still
// running on this host. A task without an owner (written before the fields
// existed) or from another host is treated as not alive, keeping the original
// "fail on recovery" behavior for those paths.
func taskOwnerAlive(task types.ToolTask) bool {
	if task.OwnerPID <= 0 {
		return false
	}
	if task.OwnerHost != "" {
		if host, err := os.Hostname(); err != nil || host != task.OwnerHost {
			return false
		}
	}
	return processAlive(task.OwnerPID)
}

// DeleteSession deletes every durable task stored under one session tree.
func (s *FileToolTaskStore) DeleteSession(ctx context.Context, flowSessionID string) (int, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	if s == nil || s.files == nil {
		return 0, errors.New("tool task store is not configured")
	}
	if err := storage.ValidatePathSegment("session id", flowSessionID); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := storage.SessionArtifactDir(flowSessionID, "tool-tasks")
	if err != nil {
		return 0, err
	}
	names, err := s.files.List(dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, name := range names {
		if err := s.files.Delete(filepath.Join(dir, name)); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// PruneTerminal deletes terminal tasks whose last update is before cutoff.
// Queued and running tasks are never removed.
func (s *FileToolTaskStore) PruneTerminal(ctx context.Context, cutoff time.Time) (int, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	if s == nil || s.files == nil {
		return 0, errors.New("tool task store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteWhereLocked(func(task types.ToolTask) bool {
		switch task.Status {
		case types.ToolTaskCompleted, types.ToolTaskFailed, types.ToolTaskCancelled:
		default:
			return false
		}
		when := task.UpdatedAt
		if when.IsZero() && task.FinishedAt != nil {
			when = *task.FinishedAt
		}
		return !when.IsZero() && when.Before(cutoff)
	})
}

func (s *FileToolTaskStore) deleteWhereLocked(match func(types.ToolTask) bool) (int, error) {
	sessions, err := s.files.List(".agents/data/sessions")
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, sessionID := range sessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			continue
		}
		dir := filepath.Join(".agents/data/sessions", sessionID, "tool-tasks")
		names, listErr := s.files.List(dir)
		if listErr != nil {
			return removed, listErr
		}
		for _, name := range names {
			if filepath.Ext(name) != ".json" {
				continue
			}
			path := filepath.Join(dir, name)
			data, readErr := s.files.Read(path)
			if readErr != nil {
				continue
			}
			var task types.ToolTask
			if err := json.Unmarshal(data, &task); err != nil {
				continue
			}
			if !match(task) {
				continue
			}
			if err := s.files.Delete(path); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}
