package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ReadTool reads file contents
type ReadTool struct {
	workspace workspace.Workspace
}

func NewReadTool(ws workspace.Workspace) *ReadTool {
	return &ReadTool{workspace: ws}
}
func (t *ReadTool) Name() string { return "Read" }
func (t *ReadTool) Description() string {
	return "Read a file's contents. A path starting with heron:// names a definition built into the engine and is read from the binary, not from the workspace.\n\n" +
		"Use Read rather than a shell command (cat, head, tail) to inspect files: the shell's output is not a workspace read. " +
		"Defaults to the whole file; pass line_start/line_end or max_bytes when only a region is needed. " +
		"A missing file returns an error naming the path."
}
func (t *ReadTool) NeedsApproval() bool { return false }
func (t *ReadTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}
func (t *ReadTool) Parameters() map[string]any {
	return map[string]any{
		"file": map[string]any{
			"type":        "string",
			"description": "Path to the file to read",
			"required":    true,
		},
		"line_start": map[string]any{
			"type":        "integer",
			"description": "1-based first line to read",
		},
		"line_end": map[string]any{
			"type":        "integer",
			"description": "1-based last line to read",
		},
		"max_bytes": map[string]any{
			"type":        "integer",
			"description": "Maximum number of bytes to return",
		},
	}
}
func (t *ReadTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	file, _ := params["file"].(string)
	if file == "" {
		return &types.ToolResult{Success: false, Error: "file parameter is required"}, nil
	}
	if t.workspace == nil {
		return &types.ToolResult{Success: false, Error: "workspace is not configured"}, nil
	}
	data, err := t.workspace.Read(ctx, workspace.ReadRequest{
		Path:      file,
		LineStart: intParam(params, "line_start"),
		LineEnd:   intParam(params, "line_end"),
		MaxBytes:  intParam(params, "max_bytes"),
		// Knowledge visibility is decided once, from the caller in ctx, so
		// all three file tools cannot disagree. See knowledge_scope.go.
		Restrict: ToolPathRestriction(ctx),
	})
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	content := data.Content
	if data.Truncated && intParam(params, "max_bytes") == 0 {
		content += fmt.Sprintf(
			"\n\n[file truncated at %d bytes: showing lines %d-%d of %d (%d of %d bytes); pass line_start/line_end or max_bytes to read more]",
			workspace.DefaultReadMaxBytes, data.LineStart, data.LineEnd, data.TotalLines, len(data.Content), data.TotalBytes)
	}
	return &types.ToolResult{
		Success: true,
		Content: content,
		Metadata: map[string]any{
			"file":        file,
			"revision":    data.Revision,
			"truncated":   data.Truncated,
			"line_start":  data.LineStart,
			"line_end":    data.LineEnd,
			"total_lines": data.TotalLines,
			"total_bytes": data.TotalBytes,
		},
		WorkspaceOps: []types.WorkspaceOperation{data.Operation},
	}, nil
}

// WriteTool writes file contents
type WriteTool struct {
	workspace workspace.Workspace
}

func NewWriteTool(ws workspace.Workspace) *WriteTool {
	return &WriteTool{workspace: ws}
}
func (t *WriteTool) Name() string { return "Write" }
func (t *WriteTool) Description() string {
	return "Write a file in one of three modes. " +
		"mode=create writes a new file and FAILS if the path already exists. " +
		"mode=replace (the default) overwrites the whole file. " +
		"mode=edit replaces old_text with new_text inside an existing file and requires " +
		"base_revision from a prior Read; old_text must match exactly once. " +
		"Prefer edit for changing part of a file."
}
func (t *WriteTool) NeedsApproval() bool { return false }
func (t *WriteTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}
func (t *WriteTool) Parameters() map[string]any {
	return map[string]any{
		"file":    map[string]any{"type": "string", "description": "Path to write", "required": true},
		"content": map[string]any{"type": "string", "description": "Complete file content for create/replace; ignored in edit mode"},
		"mode": map[string]any{"type": "string", "description": "create = new file only; replace = overwrite whole file (default); edit = surgical old_text replacement",
			"enum": []string{"create", "replace", "edit"}},
		"base_revision": map[string]any{"type": "string", "description": "Revision returned by Read. Required for edit mode"},
		"old_text":      map[string]any{"type": "string", "description": "Exact existing text to replace; must occur exactly once"},
		"new_text":      map[string]any{"type": "string", "description": "Replacement text for edit mode"},
	}
}

// writeModeOrDefault names the mode the workspace will use, so the error can
// tell the model which mode it was actually in when the parameter was missing.
// The empty string is not a mode the caller chose; it is the default.
func writeModeOrDefault(mode string) string {
	if mode == "" {
		return "replace"
	}
	return mode
}

func (t *WriteTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	file, _ := params["file"].(string)
	content, _ := params["content"].(string)
	mode, _ := params["mode"].(string)
	baseRevision, _ := params["base_revision"].(string)
	oldText, _ := params["old_text"].(string)
	newText, _ := params["new_text"].(string)
	if file == "" {
		return &types.ToolResult{Success: false, Error: "file parameter is required"}, nil
	}
	// A missing content is not an empty content. The default mode is replace,
	// so a model that truncates its output or misspells the key would otherwise
	// blank the file and be told it succeeded. Only the key's presence is
	// checked: an explicit empty string is a legitimate way to truncate a file,
	// and refusing it would break that.
	if mode != "edit" {
		if _, present := params["content"]; !present {
			return &types.ToolResult{
				Success: false,
				Error: fmt.Sprintf(
					"content is required for mode %q; pass an empty string to write an empty file",
					writeModeOrDefault(mode)),
			}, nil
		}
		if _, isString := params["content"].(string); !isString {
			return &types.ToolResult{Success: false, Error: "content must be a string"}, nil
		}
	}
	if t.workspace == nil {
		return &types.ToolResult{Success: false, Error: "workspace is not configured"}, nil
	}
	if err := configWriteGuardError(t.workspace.Root(), file); err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	result, err := t.workspace.Write(ctx, workspace.WriteRequest{
		Path:         file,
		Content:      content,
		Mode:         mode,
		BaseRevision: baseRevision,
		OldText:      oldText,
		NewText:      newText,
		// Write carries the same restriction as the read side, from the
		// same helper. Without it the deny list is bypassable by writing
		// into a restricted tree and reading the result back, and an agent
		// could plant a file in another agent's private knowledge that its
		// owner would then read as its own. See path_scope.go.
		Restrict: ToolPathRestriction(ctx),
	})
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{
		Success: true,
		Content: fmt.Sprintf("File %s successfully", result.Mode),
		Metadata: map[string]any{
			"file":          file,
			"mode":          result.Mode,
			"revision":      result.Revision,
			"matched_count": result.MatchedCount,
			"changed_bytes": result.ChangedBytes,
		},
		WorkspaceOps: []types.WorkspaceOperation{result.Operation},
	}, nil
}

// BashTool executes a command inside the configured workspace. It is
// intentionally synchronous in V1; long-running execution can later be
// lifted into the Agent Task runtime without changing the Agent-facing name.
type BashTool struct {
	workspace workspace.Workspace
	tasks     *BashTaskBook
	options   BashOptions
}

// BashOptions overrides the Bash tool's built-in deadlines with values from
// settings.json tools.bash. Zero fields keep the built-in defaults.
type BashOptions struct {
	DefaultTimeout time.Duration
	YieldTimeout   time.Duration
	PollTimeout    time.Duration
}

func NewBashTool(ws workspace.Workspace, opts ...BashOptions) *BashTool {
	tool := &BashTool{workspace: ws, tasks: newBashTaskBook()}
	if len(opts) > 0 {
		tool.options = opts[0]
	}
	return tool
}

func (t *BashTool) defaultTimeout() time.Duration {
	if t != nil && t.options.DefaultTimeout > 0 {
		return t.options.DefaultTimeout
	}
	return DefaultBashTimeout
}

func (t *BashTool) defaultYieldTimeout() time.Duration {
	if t != nil && t.options.YieldTimeout > 0 {
		return t.options.YieldTimeout
	}
	return DefaultBashYieldTimeout
}

func (t *BashTool) defaultPollTimeout() time.Duration {
	if t != nil && t.options.PollTimeout > 0 {
		return t.options.PollTimeout
	}
	return DefaultBashPollTimeout
}

func (t *BashTool) Name() string { return "Bash" }
func (t *BashTool) Description() string {
	return "Run a shell command in the workspace and return its stdout, stderr and exit code. Every command has a deadline: timeout_ms defaults to 1800000 (30 minutes).\n\n" +
		"A foreground call waits up to yield_time_ms (default 120000 = 2 minutes) for the command to finish. If it is still running then, the call returns the output so far with a bash_id and the command keeps running: call Bash with bash_id (and optional yield_time_ms) to wait for new output or exit, or Bash with bash_id and stop=true to terminate it. Output returned by a poll is only what is new since the previous call.\n\n" +
		"Use Bash for builds, tests, package managers, git and other terminal work. For files use the dedicated tools instead: Read to read, Write to change, Grep to search contents, Glob to find paths — not cat/head/tail, sed/awk, find/ls, or echo redirection.\n" +
		"- Issue independent commands as separate Bash calls in one message; chain dependent steps with &&.\n" +
		"- Pass cwd (relative to the workspace root) instead of prefixing every command with `cd <dir> &&`.\n" +
		"- A non-zero exit code is a failed call even when stdout has text: read the exit code and stderr before retrying, and do not repeat an identical failing command.\n" +
		"- A refusal from permissions or a guard is final: do not retry the same effect through another command or tool.\n" +
		"- Never run commands that wait for input or open an editor. Start servers/background children with output redirected to a file and stop them by PID; never block reading a long-lived child's pipe.\n" +
		"- Long commands: pass a larger timeout_ms when you know the work is slow; poll a yielded bash_id with a generous yield_time_ms instead of re-running the command."
}
func (t *BashTool) NeedsApproval() bool { return false }
func (t *BashTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial, Async: true}
}
func (t *BashTool) Parameters() map[string]any {
	return map[string]any{
		"command": map[string]any{"type": "string", "description": "Shell command to execute (required unless bash_id is given)"},
		"stdin":   map[string]any{"type": "string", "description": "Optional standard input"},
		"cwd": map[string]any{
			"type":        "string",
			"description": "Working directory relative to the workspace root; defaults to the workspace root",
			"aliases":     []string{"workdir", "dir"},
		},
		"timeout_ms": map[string]any{
			"type":        "integer",
			"description": "Optional timeout in milliseconds (default 1800000 = 30 minutes; a command always has a deadline)",
			"aliases":     []string{"timeout"},
		},
		"max_output_bytes": map[string]any{
			"type":        "integer",
			"description": "Maximum stdout/stderr bytes returned",
			"aliases":     []string{"max_output_tokens", "max_output"},
		},
		"bash_id": map[string]any{
			"type":        "string",
			"description": "Handle of a command returned earlier as still running: poll it or stop it instead of passing command",
		},
		"yield_time_ms": map[string]any{
			"type":        "integer",
			"description": "Milliseconds to wait before returning control. For a new command: default 120000; for polling a bash_id: default 60000",
			"aliases":     []string{"wait_ms"},
		},
		"stop": map[string]any{
			"type":        "boolean",
			"description": "With bash_id: terminate the running command (process group) and return its final output",
		},
	}
}
func (t *BashTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if bashID := strings.TrimSpace(stringParam(params, "bash_id")); bashID != "" {
		if strings.TrimSpace(stringParam(params, "command")) != "" {
			return &types.ToolResult{Success: false, Error: "pass either command or bash_id, not both"}, nil
		}
		return t.pollBashTask(ctx, params, bashID), nil
	}
	command, _ := params["command"].(string)
	if strings.TrimSpace(command) == "" {
		return &types.ToolResult{Success: false, Error: "command parameter is required"}, nil
	}
	// heron:// is a virtual path the file tools resolve against the tree
	// compiled into the binary. A shell has no such thing: it would pass the
	// string to stat(), which treats "://" as a separator, and the failure
	// reads as "<cwd>/heron:/..." — a missing file rather than a wrong tool.
	// Naming the right tool here is the whole fix; the shell cannot be taught
	// the scheme without giving it a resolver it does not have.
	if strings.Contains(command, "heron://") {
		return &types.ToolResult{Success: false, Error: "heron:// paths are resolved by the file tools (Read, Grep, Glob), not by a shell: read the file with Read and pass what you need into the command"}, nil
	}
	if t.workspace == nil {
		return &types.ToolResult{Success: false, Error: "workspace is not configured"}, nil
	}
	if t.tasks == nil {
		t.tasks = newBashTaskBook()
	}
	t.tasks.cleanup()

	yieldMS := intParam(params, "yield_time_ms")
	if yieldMS <= 0 {
		yieldMS = int(defaultDuration(t.defaultYieldTimeout(), DefaultBashYieldTimeout) / time.Millisecond)
	}
	timeoutMS := intParam(params, "timeout_ms")
	if timeoutMS <= 0 {
		timeoutMS = int(defaultDuration(t.defaultTimeout(), DefaultBashTimeout) / time.Millisecond)
	}
	task := t.startBashTask(ctx, params, timeoutMS)
	timer := time.NewTimer(time.Duration(yieldMS) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-task.done:
		return t.finalBashResult(task), nil
	case <-ctx.Done():
		task.cancelTask()
		select {
		case <-task.done:
		case <-time.After(2 * time.Second):
		}
		result := t.finalBashResult(task)
		if result.Success {
			result.Success = false
		}
		if ctx.Err() == context.DeadlineExceeded {
			result.Error = "command timed out"
			if result.Metadata != nil {
				result.Metadata["status"] = "timed_out"
				result.Metadata["timed_out"] = true
			}
		} else if result.Error == "" {
			result.Error = "command canceled"
		}
		return result, nil
	case <-timer.C:
		if task.finishedState() {
			return t.finalBashResult(task), nil
		}
		return t.runningBashResult(task), nil
	}
}

func toolError(err error, exitCode int, timedOut, canceled bool) string {
	if timedOut {
		return "command timed out"
	}
	if canceled {
		return "command canceled"
	}
	if err != nil && exitCode == 0 {
		return err.Error()
	}
	if exitCode != 0 {
		return fmt.Sprintf("command exited with code %d", exitCode)
	}
	return ""
}

// DefaultBashTimeout bounds a Bash command that did not specify timeout_ms.
//
// A command with no deadline is the one failure mode the engine cannot recover
// from: if the process never exits, the AgentTurn never finishes, no
// completion/failure event is written, and the session is left stuck in
// "running" forever (see ISSUE-bash-timeout-grandchild-hang and
// ISSUE-tui-no-recovery-entry-deadlock). The model may override this per call
// with timeout_ms, but it may not opt out of having a deadline at all.
//
// The default is generous because the engine cannot know whether a command is
// a two-second git status or a twenty-minute build; deployments narrow it
// through settings.json tools.bash when they know their workload.
const DefaultBashTimeout = 30 * time.Minute

func commandContext(ctx context.Context, timeoutMS int) (context.Context, context.CancelFunc) {
	if timeoutMS <= 0 {
		timeoutMS = int(DefaultBashTimeout / time.Millisecond)
	}
	return context.WithTimeout(ctx, durationFromMilliseconds(timeoutMS))
}

// defaultDuration picks the first positive value, else the built-in default.
func defaultDuration(values ...time.Duration) time.Duration {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func durationFromMilliseconds(value int) time.Duration {
	return time.Duration(value) * time.Millisecond
}

func intParam(params map[string]any, key string) int {
	value, ok := params[key]
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return int(parsed)
	default:
		return 0
	}
}

func stringParam(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}

func boolParam(params map[string]any, key string) bool {
	value, _ := params[key].(bool)
	return value
}

// GrepTool searches file contents
type GrepTool struct {
	workspace workspace.Workspace
}

func NewGrepTool(ws workspace.Workspace) *GrepTool {
	return &GrepTool{workspace: ws}
}
func (t *GrepTool) Name() string { return "Grep" }
func (t *GrepTool) Description() string {
	return "Search file contents for a pattern (plain text unless regex=true) and return file:line matches. path limits the search to a file or directory; include filters by filename (e.g. *.go); ignore_case, regex, max_results and max_chars shape the result.\n" +
		"- Use Grep rather than a shell grep/rg: it applies the caller's path restrictions and returns matches in one place.\n" +
		"- Start narrow (a directory or an include pattern); widen only when the first search misses.\n" +
		"- An empty result means the pattern is not in the searched scope, not that the file is missing."
}
func (t *GrepTool) NeedsApproval() bool { return false }
func (t *GrepTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}
func (t *GrepTool) Parameters() map[string]any {
	return map[string]any{
		"pattern":     map[string]any{"type": "string", "description": "Text or regular expression to search for", "required": true},
		"path":        map[string]any{"type": "string", "description": "File or directory to search in"},
		"include":     map[string]any{"type": "string", "description": "Optional filename pattern such as *.go"},
		"regex":       map[string]any{"type": "boolean", "description": "Interpret pattern as a regular expression"},
		"ignore_case": map[string]any{"type": "boolean", "description": "Ignore case when matching"},
		"max_results": map[string]any{"type": "integer", "description": "Maximum number of matching lines", "aliases": []string{"head_limit", "limit"}},
		"max_chars":   map[string]any{"type": "integer", "description": "Maximum result characters", "aliases": []string{"max_output_chars"}},
	}
}
func (t *GrepTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	pattern, _ := params["pattern"].(string)
	searchPath, _ := params["path"].(string)
	if pattern == "" {
		return &types.ToolResult{Success: false, Error: "pattern is required"}, nil
	}
	if t.workspace == nil {
		return &types.ToolResult{Success: false, Error: "workspace is not configured"}, nil
	}
	search, err := t.workspace.Search(ctx, workspace.SearchRequest{
		Pattern:    pattern,
		Path:       searchPath,
		Include:    stringParam(params, "include"),
		Regex:      boolParam(params, "regex"),
		IgnoreCase: boolParam(params, "ignore_case"),
		MaxResults: intParam(params, "max_results"),
		MaxChars:   intParam(params, "max_chars"),
		// The restriction follows the caller, not the search path: a search
		// rooted at the workspace root must not surface a private knowledge
		// file several levels down. See knowledge_scope.go.
		Restrict: ToolPathRestriction(ctx),
	})
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	lines := make([]string, 0, len(search.Matches))
	for _, match := range search.Matches {
		lines = append(lines, fmt.Sprintf("%s:%d: %s", match.Path, match.Line, match.Content))
	}
	return &types.ToolResult{
		Success: true,
		Content: joinLines(lines),
		Metadata: map[string]any{
			"matches":   len(search.Matches),
			"truncated": search.Truncated,
		},
		WorkspaceOps: []types.WorkspaceOperation{search.Operation},
	}, nil
}

// GlobTool matches file patterns
type GlobTool struct {
	workspace workspace.Workspace
}

func NewGlobTool(ws workspace.Workspace) *GlobTool {
	return &GlobTool{workspace: ws}
}
func (t *GlobTool) Name() string { return "Glob" }
func (t *GlobTool) Description() string {
	return "List paths matching a glob pattern (e.g. **/*.go), matched from the workspace root. include_dirs includes directories; max_results bounds the list.\n" +
		"- Use Glob to discover paths, then Read the one you need instead of guessing a path you have not seen.\n" +
		"- A narrow pattern is cheaper than a broad one that returns hundreds of paths."
}
func (t *GlobTool) NeedsApproval() bool { return false }
func (t *GlobTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}
func (t *GlobTool) Parameters() map[string]any {
	return map[string]any{
		"pattern":      map[string]any{"type": "string", "description": "Glob pattern (e.g., **/*.go)", "required": true},
		"max_results":  map[string]any{"type": "integer", "description": "Maximum number of paths", "aliases": []string{"head_limit", "limit"}},
		"include_dirs": map[string]any{"type": "boolean", "description": "Include matching directories"},
	}
}
func (t *GlobTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	pattern, _ := params["pattern"].(string)
	if pattern == "" {
		return &types.ToolResult{Success: false, Error: "pattern is required"}, nil
	}
	if t.workspace == nil {
		return &types.ToolResult{Success: false, Error: "workspace is not configured"}, nil
	}
	matches, err := t.workspace.GlobWithOptions(ctx, workspace.GlobRequest{
		Pattern:     pattern,
		MaxResults:  intParam(params, "max_results"),
		IncludeDirs: boolParam(params, "include_dirs"),
		// Glob walks from the workspace root, so without this a pattern as
		// broad as **/*.md would list other agents' private knowledge
		// filenames even though their contents are restricted.
		Restrict: ToolPathRestriction(ctx),
	})
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{
		Success:  true,
		Content:  joinLines(matches),
		Metadata: map[string]any{"matches": len(matches)},
	}, nil
}

// TodoStore holds one Agent process's todo list.
//
// The tools used to accept everything and answer "Todos updated" / "No todos"
// without storing anything: the model believed it had recorded a plan and moved
// on, while the list it read back was always empty. A leftover stub that reports
// success is worse than a missing tool — the model cannot tell it apart from a
// working one.
type TodoStore struct {
	mu    sync.Mutex
	items []string
}

func NewTodoStore() *TodoStore { return &TodoStore{} }

func (s *TodoStore) Replace(items []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append([]string(nil), items...)
}

func (s *TodoStore) Items() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.items...)
}

// TodoWriteTool writes todo list
type TodoWriteTool struct{ store *TodoStore }

func NewTodoWriteTool(store *TodoStore) *TodoWriteTool {
	if store == nil {
		store = NewTodoStore()
	}
	return &TodoWriteTool{store: store}
}
func (t *TodoWriteTool) Name() string        { return "TodoWrite" }
func (t *TodoWriteTool) Description() string { return "Write todo items" }
func (t *TodoWriteTool) NeedsApproval() bool { return false }
func (t *TodoWriteTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}
func (t *TodoWriteTool) Parameters() map[string]any {
	return map[string]any{
		"items": map[string]any{"type": "array", "description": "List of todo items"},
	}
}
func (t *TodoWriteTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	raw, ok := params["items"]
	if !ok {
		return &types.ToolResult{Success: false, Error: "items is required"}, nil
	}
	items, err := toStringSlice(raw)
	if err != nil {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("items: %v", err)}, nil
	}
	t.store.Replace(items)
	return &types.ToolResult{
		Success:  true,
		Content:  fmt.Sprintf("Todos updated: %d item(s)\n%s", len(items), strings.Join(items, "\n")),
		Metadata: map[string]any{"items": len(items)},
	}, nil
}

// TodoReadTool reads todo list
type TodoReadTool struct{ store *TodoStore }

func NewTodoReadTool(store *TodoStore) *TodoReadTool {
	if store == nil {
		store = NewTodoStore()
	}
	return &TodoReadTool{store: store}
}
func (t *TodoReadTool) Name() string        { return "TodoRead" }
func (t *TodoReadTool) Description() string { return "Read todo items" }
func (t *TodoReadTool) NeedsApproval() bool { return false }
func (t *TodoReadTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}
func (t *TodoReadTool) Parameters() map[string]any {
	return map[string]any{}
}
func (t *TodoReadTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	items := t.store.Items()
	if len(items) == 0 {
		return &types.ToolResult{Success: true, Content: "No todos", Metadata: map[string]any{"items": 0}}, nil
	}
	return &types.ToolResult{
		Success:  true,
		Content:  strings.Join(items, "\n"),
		Metadata: map[string]any{"items": len(items)},
	}, nil
}

// toStringSlice converts the decoded JSON array into strings, rejecting shapes
// the model is likely to send by mistake (a bare string, nested objects).
func toStringSlice(raw any) ([]string, error) {
	switch value := raw.(type) {
	case []string:
		return value, nil
	case []any:
		items := make([]string, 0, len(value))
		for index, entry := range value {
			text, ok := entry.(string)
			if !ok {
				return nil, fmt.Errorf("item %d is %T, want a string", index, entry)
			}
			items = append(items, text)
		}
		return items, nil
	case string:
		return []string{value}, nil
	default:
		return nil, fmt.Errorf("want an array of strings, got %T", raw)
	}
}

// Helper functions
func joinLines(lines []string) string {
	result := ""
	for _, line := range lines {
		result += line + "\n"
	}
	return result
}
