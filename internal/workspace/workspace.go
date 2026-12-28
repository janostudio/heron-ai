package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/builtin"
	"github.com/heron-ai/heron-engine/internal/osenv"
	"github.com/heron-ai/heron-engine/pkg/types"
)

var (
	ErrPathOutsideWorkspace = errors.New("path escapes workspace")
	ErrRevisionConflict     = errors.New("workspace revision conflict")
	ErrFileExists           = errors.New("file already exists")
	ErrFileNotFound         = errors.New("file not found")
	// ErrPathNotReadable is the path restriction's refusal. It is a separate
	// error from ErrFileNotFound because the two send the reader in opposite
	// directions: "not found" points at a spelling mistake, while "outside what
	// this tool can read" points at another tool. It still withholds existence —
	// every path the restriction excludes answers this way whether or not
	// anything is there, so it cannot be used to probe.
	ErrPathNotReadable     = errors.New("path is outside what this tool can read")
	ErrEditTargetNotFound  = errors.New("edit target not found")
	ErrEditTargetAmbiguous = errors.New("edit target is ambiguous")
)

const (
	DefaultReadMaxBytes     = 16 * 1024
	DefaultSearchMaxBytes   = 1024 * 1024
	DefaultSearchMaxChars   = 64 * 1024
	DefaultSearchMaxResults = 500
	DefaultCommandMaxBytes  = 64 * 1024
	DefaultGlobMaxResults   = 10_000

	// commandWaitDelay bounds how long cmd.Wait waits for the captured output
	// pipes to close after the process (group) has been killed. Without it a
	// grandchild that escaped the process group (setsid) and still holds the
	// pipe could block Wait indefinitely. See setProcessGroup in
	// exec_process_unix.go for the group mechanics.
	commandWaitDelay = 500 * time.Millisecond

	// hardReadLimitBytes bounds how much of a file is loaded into memory at
	// all. The caller-facing max_bytes decides what is returned; this is the
	// backstop that keeps a huge file (or a device node) from being read whole.
	hardReadLimitBytes = 16 * 1024 * 1024
)

// localWorkspace is the concrete local-filesystem backend. It implements the
// Workspace interface. The private resolve / ensureResolvedWithinWorkspace
// helpers stay on this type (not on the interface) since only the local
// backend needs them.
type localWorkspace struct {
	root string
	// injectEnv 是注入每条子进程（command call 与 Bash 工具）的全局环境变量。
	// 由 runtime 从 settings.json 的 env 段解析后传入；nil 表示不注入。
	injectEnv map[string]string
	// readRoots 是主 workspace 根之外允许 READ 的目录，已解析为绝对路径。
	// 典型场景：engine 的 cwd 是 heron-ai/，而它要读的代码目录在上一级。
	// 写入一律拒绝——只读扩展不是第二个 workspace。
	readRoots []string
	// writeRoots 是主 workspace 根之外允许 READ AND WRITE 的目录，已解析为
	// 绝对路径。典型场景：池槽位放在 workspace 根外，编辑工具要能直接写它。
	// 目录内的路径仍按普通 workspace 路径解析、受同一套 restriction 约束。
	writeRoots []string
}

// NewLocal 构造本地执行后端。injectEnv 可选（可变参数）：传入时其键值会
// 注入每条子进程（覆盖同名进程环境变量）。
func NewLocal(root string, injectEnv ...map[string]string) (Workspace, error) {
	return NewLocalWithReadRoots(root, nil, injectEnv...)
}

// NewLocalWithReadRoots 构造带"根外只读目录"的本地后端。
//
// readRoots 里的目录对 Read/Grep/Glob/CodeNav 可见，对 Write/Edit 不可见。
// 加这个能力的原因是一个具体冲突：engine 的工作区根是进程 cwd（例如
// 引擎仓库自身），而它要操作的业务仓库在上一级
// （工作区根之外的另一个目录）。路径校验按根拒绝，模型只能改走 Bash——而 Bash 不受
// 这套校验约束，反而把边界绕过去了。给出一个显式的只读扩展比留这个后门安全。
func NewLocalWithReadRoots(root string, readRoots []string, injectEnv ...map[string]string) (Workspace, error) {
	return NewLocalWithRoots(root, readRoots, nil, injectEnv...)
}

// NewLocalWithRoots is NewLocalWithReadRoots plus writeRoots: directories
// outside the workspace root that are readable and writable, for worktrees the
// deployment keeps beside the workspace. A write root is resolved and checked
// like an in-workspace path; a path under readRoots stays read-only.
func NewLocalWithRoots(root string, readRoots, writeRoots []string, injectEnv ...map[string]string) (Workspace, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("workspace root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root: %w", err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, fmt.Errorf("stat workspace root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace root is not a directory")
	}
	var env map[string]string
	if len(injectEnv) > 0 {
		env = injectEnv[0]
	}
	normalizedReadRoots := normalizeExternalRoots(readRoots, "read-only root")
	normalizedWriteRoots := normalizeExternalRoots(writeRoots, "write root")
	// A root listed in both is writable: the wider permission wins, which is
	// what an operator listing it twice would mean.
	for _, root := range normalizedWriteRoots {
		normalizedReadRoots = append(normalizedReadRoots, root)
	}
	return &localWorkspace{
		root:       filepath.Clean(absolute),
		injectEnv:  env,
		readRoots:  dedupeClean(normalizedReadRoots),
		writeRoots: dedupeClean(normalizedWriteRoots),
	}, nil
}

// normalizeExternalRoots resolves the configured out-of-workspace roots once,
// at construction: the permit checks are prefix comparisons, so a root kept in
// its own spelling would never match the resolved path the tools open.
//
// A missing root is skipped rather than failing construction: these entries
// are optional extensions of the workspace, and relative entries resolve
// against the process cwd, so a config right in one deployment is wrong in
// another. Refusing to start over it turns a missing convenience into an
// outage.
func normalizeExternalRoots(candidates []string, label string) []string {
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		abs, absErr := filepath.Abs(candidate)
		if absErr != nil {
			continue
		}
		resolved, resolveErr := filepath.EvalSymlinks(abs)
		if resolveErr != nil {
			continue
		}
		out = append(out, filepath.Clean(resolved))
	}
	return out
}

func dedupeClean(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// permitsWriteRoot reports whether path (resolved, absolute) sits inside one
// of the configured write roots.
func (s *localWorkspace) permitsWriteRoot(path string) bool {
	for _, root := range s.writeRoots {
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// permitsReadRoot reports whether path (resolved, absolute) sits inside one of
// the configured read-only roots.
func (s *localWorkspace) permitsReadRoot(path string) bool {
	for _, root := range s.readRoots {
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (s *localWorkspace) Root() string {
	return s.root
}

func (s *localWorkspace) IsRemote() bool { return false }

// ResolvePathForTool validates and returns the workspace-relative path for
// optional Tools that need to pass a path to an external helper.
//
// A virtual path is returned as it came in: it names a file inside the binary,
// so there is nothing to resolve, and rewriting it into a disk path would hand
// the caller a location that does not exist.
func (s *localWorkspace) ResolvePathForTool(path string) (string, string, error) {
	if _, ok := builtin.ResolveSkillPath(path); ok {
		return path, path, nil
	}
	return s.resolve(path)
}

// ResolvePathForToolRestricted is ResolvePathForTool with the caller's path
// restriction applied.
//
// It exists because resolving a path and being allowed to use it are two
// different questions, and a helper that answers only the first hands a
// restricted path straight to an external command. CodeNav does exactly that:
// it resolves the file and then passes the workspace root to a language server
// that will happily read anything under it.
//
// The path is normalized the same way the read paths normalize theirs, so a
// restriction cannot be defeated by spelling.
func (s *localWorkspace) ResolvePathForToolRestricted(path string, restrict Restriction) (string, string, error) {
	full, relative, err := s.resolve(path)
	if err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(relative) && !restrict.permits(relative) {
		// Same shape as Read: a tool-boundary answer that says nothing about
		// whether the path exists, so it cannot be used to probe.
		return "", "", fmt.Errorf("%w: %s", ErrPathNotReadable, relative)
	}
	return full, relative, nil
}

// NewOperationID returns a unique operation identifier for external Tools
// that publish WorkspaceOperation audit facts.
func NewOperationID() string {
	return newOperationID()
}

type CommandRequest struct {
	TurnID  string
	Command string
	Args    []string
	Env     []string
	// ExtraEnv is the caller's own overlay, applied last and therefore winning
	// over both Env and the workspace's configured env. It carries facts the
	// engine knows and the process cannot derive — the session and turn a tool
	// call belongs to — so a configured env must not be able to shadow them.
	ExtraEnv map[string]string
	Stdin    string
	Shell    string
	// Dir is the command's working directory, relative to the workspace root.
	// Empty runs in the root, which is what callers that never set it already
	// get; a value that leaves the workspace is refused.
	Dir            string
	Kind           string
	MaxOutputBytes int
	// OnOutput receives command output as it is produced, before the command
	// exits. It is best-effort: the final CommandResult still carries the
	// bounded output. A background-aware caller uses it to stream chunks and
	// detect a command that has gone silent.
	OnOutput func(stream string, chunk []byte)
}

type CommandResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	TimedOut  bool
	Canceled  bool
	Truncated bool
	Operation types.WorkspaceOperation
}

func (s *localWorkspace) Run(ctx context.Context, req CommandRequest) (CommandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now().UTC()
	if strings.TrimSpace(req.Command) == "" {
		return CommandResult{}, errors.New("command is required")
	}

	var cmd *exec.Cmd
	if len(req.Args) == 0 {
		shell := req.Shell
		if shell == "" {
			shell = "/bin/sh"
		}
		cmd = exec.CommandContext(ctx, shell, "-c", req.Command)
	} else {
		cmd = exec.CommandContext(ctx, req.Command, req.Args...)
	}
	// The command runs through a shell, and the shell may fork (a pipeline
	// like `grep ... | head`, or `sleep 30 & wait`, always forks; on Linux even
	// a plain command through dash forks). A forked grandchild inherits the
	// captured stdout, so the default CommandContext cancel — which kills only
	// the shell — leaves the grandchild holding the pipe and cmd.Run blocks
	// until it exits on its own, making timeout_ms a no-op and hanging the
	// AgentTurn forever. Put the command in its own process group and cancel by
	// killing the whole group.
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	// Last resort for a grandchild that left the group (setsid) and still holds
	// the pipe: once the shell is gone, Wait gives up on the pipe rather than
	// blocking for as long as that grandchild lives.
	cmd.WaitDelay = commandWaitDelay
	cmd.Dir = s.root
	if dir := strings.TrimSpace(req.Dir); dir != "" {
		resolved, _, err := s.resolve(dir)
		if err != nil {
			return CommandResult{}, err
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || !info.IsDir() {
			return CommandResult{}, fmt.Errorf("cwd %q is not a directory", dir)
		}
		cmd.Dir = resolved
	}
	// 子进程环境 = 调用方给定的 env（非空则以它为底，保持既有语义）或进程
	// 环境，再叠加注入的全局 env（后者覆盖同名）。无注入且无 req.Env 时结果
	// 等于 os.Environ()，与 exec 的默认继承一致。
	base := req.Env
	if len(base) == 0 {
		base = os.Environ()
	}
	cmd.Env = osenv.Merge(osenv.Merge(base, s.injectEnv), req.ExtraEnv)
	cmd.Stdin = strings.NewReader(req.Stdin)
	var stdout, stderr limitedBuffer
	outputLimit := req.MaxOutputBytes
	if outputLimit <= 0 {
		outputLimit = DefaultCommandMaxBytes
	}
	stdout.limit = outputLimit
	stderr.limit = outputLimit
	if req.OnOutput != nil {
		cmd.Stdout = io.MultiWriter(&stdout, outputCallback{stream: "stdout", sink: req.OnOutput})
		cmd.Stderr = io.MultiWriter(&stderr, outputCallback{stream: "stderr", sink: req.OnOutput})
	} else {
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
	}
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		exitCode = 1
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		}
	}
	kind := req.Kind
	if kind == "" {
		kind = "test"
	}
	timedOut := ctx != nil && ctx.Err() == context.DeadlineExceeded
	canceled := ctx != nil && ctx.Err() == context.Canceled
	result := CommandResult{
		Stdout:    stdout.String(),
		Stderr:    stderr.String(),
		ExitCode:  exitCode,
		TimedOut:  timedOut,
		Canceled:  canceled,
		Truncated: stdout.truncated || stderr.truncated,
		Operation: types.WorkspaceOperation{
			OperationID: newOperationID(),
			TurnID:      req.TurnID,
			Kind:        kind,
			Command:     req.Command,
			ExitCode:    exitCode,
			Truncated:   stdout.truncated || stderr.truncated,
			Summary:     fmt.Sprintf("run %s %s", kind, req.Command),
			StartedAt:   start,
			FinishedAt:  time.Now().UTC(),
		},
	}
	return result, err
}
