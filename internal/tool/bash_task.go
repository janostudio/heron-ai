package tool

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Bash yield/background defaults. A foreground Bash call waits up to
// DefaultBashYieldTimeout for completion; after that the command keeps running
// and the call returns a bash_id so the model can poll or stop it. A poll waits
// up to DefaultBashPollTimeout, so a long-running command is one call per
// minute rather than a 10-minute silent block.
const (
	DefaultBashYieldTimeout = 2 * time.Minute
	DefaultBashPollTimeout  = time.Minute
	bashStallHintAfter      = 30 * time.Second
	bashTaskResultTTL       = 10 * time.Minute
)

// bashTask is one command that outlived the tool call that started it.
type bashTask struct {
	id        string
	startedAt time.Time

	mu            sync.Mutex
	stdout        []byte
	stderr        []byte
	limit         int
	truncated     bool
	cursorOut     int
	cursorErr     int
	lastOutput    time.Time
	finished      bool
	result        workspace.CommandResult
	runErr        error
	stopRequested bool

	cancel context.CancelFunc
	done   chan struct{}
}

func newBashTask(id string, limit int, cancel context.CancelFunc) *bashTask {
	now := time.Now().UTC()
	return &bashTask{
		id:         id,
		startedAt:  now,
		limit:      limit,
		lastOutput: now,
		cancel:     cancel,
		done:       make(chan struct{}),
	}
}

func (t *bashTask) onOutput(stream string, chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	t.mu.Lock()
	if stream == "stderr" {
		t.appendLocked(&t.stderr, chunk)
	} else {
		t.appendLocked(&t.stdout, chunk)
	}
	t.lastOutput = time.Now().UTC()
	t.mu.Unlock()
}

func (t *bashTask) appendLocked(dst *[]byte, chunk []byte) {
	if t.limit <= 0 {
		*dst = append(*dst, chunk...)
		return
	}
	remaining := t.limit - len(*dst)
	if remaining <= 0 {
		t.truncated = true
		return
	}
	if len(chunk) > remaining {
		chunk = chunk[:remaining]
		t.truncated = true
	}
	*dst = append(*dst, chunk...)
}

func (t *bashTask) finish(result workspace.CommandResult, err error) {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	t.result = result
	t.runErr = err
	close(t.done)
	t.mu.Unlock()
}

func (t *bashTask) finishedState() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.finished
}

func (t *bashTask) cancelTask() {
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// takeDelta returns output produced since the previous delivery and advances
// the read cursor, so a poll answers with new output instead of repeating
// everything the model has already seen.
func (t *bashTask) takeDelta() (string, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := string(t.stdout[t.cursorOut:])
	errOut := string(t.stderr[t.cursorErr:])
	t.cursorOut = len(t.stdout)
	t.cursorErr = len(t.stderr)
	return out, errOut
}

// BashTaskBook lives on BashTool and keeps the commands that yielded control
// back to the model.
type BashTaskBook struct {
	mu     sync.Mutex
	tasks  map[string]*bashTask
	nextID uint64
}

func newBashTaskBook() *BashTaskBook {
	return &BashTaskBook{tasks: make(map[string]*bashTask)}
}

func (b *BashTaskBook) add(task *bashTask) {
	b.mu.Lock()
	b.tasks[task.id] = task
	b.mu.Unlock()
}

func (b *BashTaskBook) get(id string) *bashTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tasks[id]
}

func (b *BashTaskBook) nextTaskID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	return fmt.Sprintf("bash_%d_%d", time.Now().UnixNano(), b.nextID)
}

func (b *BashTaskBook) cleanup() {
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, task := range b.tasks {
		task.mu.Lock()
		finished, started := task.finished, task.startedAt
		task.mu.Unlock()
		if finished && now.Sub(started) > bashTaskResultTTL {
			delete(b.tasks, id)
		}
	}
}

// ensureTmpDir creates the session temporary directory when the workspace is
// local and returns its absolute path for HERON_TMP_DIR. A shell writes to
// a temporary path with redirection before any file tool has had a chance to
// create the parent directory, so Bash has to create it itself. Remote
// workspaces are left alone: their paths do not live on this filesystem, and
// the agent's own `mkdir -p` handles them.
func (t *BashTool) ensureTmpDir(sessionID string) string {
	if t.workspace == nil {
		return ""
	}
	relative := storage.SessionTmpDir(sessionID)
	if relative == "" {
		return ""
	}
	root := t.workspace.Root()
	if root == "" {
		return ""
	}
	full := filepath.Join(root, filepath.FromSlash(relative))
	if t.workspace.IsRemote() {
		return full
	}
	if err := os.MkdirAll(full, 0o700); err != nil {
		return ""
	}
	return full
}

// startBashTask launches a Bash command in its own goroutine with streaming
// output attached. The command runs on its own deadline + explicit stop path,
// not on the per-call context, so a yielded command keeps running across the
// tool call that started it.
func (t *BashTool) startBashTask(ctx context.Context, params map[string]any, timeoutMS int) *bashTask {
	limit := intParam(params, "max_output_bytes")
	if limit <= 0 {
		limit = workspace.DefaultCommandMaxBytes
	}
	// The command outlives this tool call: the agent runtime cancels the
	// per-call context as soon as Execute returns, so binding the process to it
	// killed a yielded command before the model could poll it. Lifetime is
	// bounded by timeout_ms plus the explicit stop path instead.
	execCtx, cancel := commandContext(context.Background(), timeoutMS)
	task := newBashTask(t.tasks.nextTaskID(), limit, cancel)
	scope, _ := types.ToolScopeFromContext(ctx)
	env := scope.ToolEnv()
	if tmpDir := t.ensureTmpDir(scope.FlowSessionID); tmpDir != "" {
		env["HERON_TMP_DIR"] = tmpDir
	}
	req := workspace.CommandRequest{
		Command:        stringParam(params, "command"),
		Stdin:          stringParam(params, "stdin"),
		Shell:          "/bin/bash",
		Dir:            stringParam(params, "cwd"),
		Kind:           "bash",
		MaxOutputBytes: limit,
		ExtraEnv:       env,
		OnOutput:       task.onOutput,
	}
	t.tasks.add(task)
	go func() {
		result, err := t.workspace.Run(execCtx, req)
		task.finish(result, err)
		cancel()
	}()
	return task
}

func (t *BashTool) lookupTask(id string) *bashTask {
	if t.tasks == nil {
		return nil
	}
	return t.tasks.get(strings.TrimSpace(id))
}

func (t *BashTool) finalBashResult(task *bashTask) *types.ToolResult {
	task.mu.Lock()
	finished := task.finished
	result := task.result
	runErr := task.runErr
	stopRequested := task.stopRequested
	taskTruncated := task.truncated
	task.mu.Unlock()
	if !finished {
		return t.runningBashResult(task)
	}
	out, errOut := task.takeDelta()
	content := out
	if errOut != "" {
		if content != "" {
			content += "\n"
		}
		content += errOut
	}
	success := runErr == nil && result.ExitCode == 0 && !result.TimedOut && !result.Canceled
	errorText := toolError(runErr, result.ExitCode, result.TimedOut, result.Canceled)
	if errorText != "" && !success {
		if tail := errorDetailTail(errOut); tail != "" {
			errorText += ": " + tail
		}
	}
	status := "completed"
	switch {
	case stopRequested && result.Canceled:
		status = "stopped"
		errorText = "command stopped"
	case result.TimedOut:
		status = "timed_out"
	case result.Canceled:
		status = "canceled"
	case !success:
		status = "failed"
	}
	if runErr != nil && content == "" {
		content = runErr.Error()
	}
	message := map[string]any{
		"status":    status,
		"bash_id":   task.id,
		"exit_code": result.ExitCode,
		"timed_out": result.TimedOut,
		"canceled":  result.Canceled,
		"truncated": result.Truncated || taskTruncated,
		"stdout":    out,
		"stderr":    errOut,
	}
	return &types.ToolResult{
		Success:      success,
		Content:      content,
		Error:        errorText,
		Metadata:     message,
		WorkspaceOps: []types.WorkspaceOperation{result.Operation},
	}
}

// errorDetailTail keeps the end of stderr next to the exit code so a failed
// command says why it failed; the model gets a reason it can act on instead of
// a bare number.
func errorDetailTail(stderr string) string {
	trimmed := strings.TrimSpace(stderr)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	const limit = 300
	if len(runes) > limit {
		runes = runes[len(runes)-limit:]
	}
	return strings.TrimSpace(string(runes))
}

func (t *BashTool) runningBashResult(task *bashTask) *types.ToolResult {
	out, errOut := task.takeDelta()
	task.mu.Lock()
	startedAt := task.startedAt
	lastOutput := task.lastOutput
	truncated := task.truncated
	task.mu.Unlock()
	now := time.Now().UTC()
	elapsed := now.Sub(startedAt).Round(time.Second)
	idle := now.Sub(lastOutput).Round(time.Second)

	content := out
	if errOut != "" {
		if content != "" {
			content += "\n"
		}
		content += errOut
	}
	if content != "" {
		content += "\n\n"
	}
	content += fmt.Sprintf("Command is still running (bash_id=%s, elapsed %s, no output for %s).", task.id, elapsed, idle)
	if now.Sub(lastOutput) >= bashStallHintAfter {
		content += fmt.Sprintf(
			" It has produced no output for %s. That is normal for some slow builds and tests, but could also mean it is stalled or waiting for input. Keep polling with bash_id=%q if you expected a slow silent command; otherwise terminate it with Bash(bash_id=%q, stop=true).",
			idle.Round(time.Second), task.id, task.id)
	} else {
		content += fmt.Sprintf(
			" Use Bash with bash_id=%q to wait for new output or exit, or Bash with bash_id=%q and stop=true to terminate it.",
			task.id, task.id)
	}
	message := map[string]any{
		"status":     "running",
		"bash_id":    task.id,
		"elapsed_ms": now.Sub(startedAt).Milliseconds(),
		"idle_ms":    now.Sub(lastOutput).Milliseconds(),
		"truncated":  truncated,
		"stdout":     out,
		"stderr":     errOut,
	}
	return &types.ToolResult{Success: true, Content: content, Metadata: message}
}

func (t *BashTool) pollBashTask(ctx context.Context, params map[string]any, id string) *types.ToolResult {
	task := t.lookupTask(id)
	if task == nil {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("unknown bash_id %q (it may have expired)", id)}
	}
	if boolParam(params, "stop") {
		return t.stopBashTask(task)
	}
	waitMS := intParam(params, "yield_time_ms")
	if waitMS <= 0 {
		poll := t.defaultPollTimeout()
		if poll <= 0 {
			poll = DefaultBashPollTimeout
		}
		waitMS = int(poll / time.Millisecond)
	}
	timer := time.NewTimer(time.Duration(waitMS) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-task.done:
		return t.finalBashResult(task)
	case <-timer.C:
		if task.finishedState() {
			return t.finalBashResult(task)
		}
		return t.runningBashResult(task)
	case <-ctx.Done():
		// The caller's turn was cancelled while waiting: take the command down
		// with it rather than leaving an unwatched process behind.
		task.cancelTask()
		select {
		case <-task.done:
			return t.finalBashResult(task)
		case <-time.After(2 * time.Second):
		}
		if ctx.Err() == context.DeadlineExceeded {
			return &types.ToolResult{Success: false, Error: "command timed out", Metadata: map[string]any{
				"status": "timed_out", "bash_id": task.id, "timed_out": true,
			}}
		}
		return &types.ToolResult{Success: false, Error: "command canceled", Metadata: map[string]any{
			"status": "canceled", "bash_id": task.id,
		}}
	}
}

func (t *BashTool) stopBashTask(task *bashTask) *types.ToolResult {
	task.mu.Lock()
	if !task.finished {
		task.stopRequested = true
	}
	cancel := task.cancel
	task.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {
	case <-task.done:
	case <-time.After(3 * time.Second):
	}
	if task.finishedState() {
		return t.finalBashResult(task)
	}
	return t.runningBashResult(task)
}
