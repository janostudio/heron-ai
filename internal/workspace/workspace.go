package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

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
	normalizedRoots := make([]string, 0, len(readRoots))
	for _, candidate := range readRoots {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		abs, absErr := filepath.Abs(candidate)
		if absErr != nil {
			return nil, fmt.Errorf("resolve read-only root %q: %w", candidate, absErr)
		}
		// Resolve symlinks once at construction: the permit check below is a
		// prefix comparison, and a link recorded in its own spelling would
		// never match the resolved path the tools actually open.
		resolved, resolveErr := filepath.EvalSymlinks(abs)
		if resolveErr != nil {
			// A read-only root is an optional extension of the workspace, not a
			// precondition for running: relative entries resolve against the
			// process cwd, so a config that is right in one deployment is wrong
			// in another. Refusing to start over it turns a missing convenience
			// into an outage (test instance under /tmp, 2026-10-27).
			continue
		}
		normalizedRoots = append(normalizedRoots, filepath.Clean(resolved))
	}
	return &localWorkspace{
		root:      filepath.Clean(absolute),
		injectEnv: env,
		readRoots: normalizedRoots,
	}, nil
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

type ReadRequest struct {
	TurnID    string
	Path      string
	LineStart int
	LineEnd   int
	MaxBytes  int
	// Restrict is the caller's path restriction. See restrict.go: the walk
	// checks it per returned path, and Read checks the resolved path before
	// opening the file.
	Restrict Restriction
}

type ReadResult struct {
	Content    string
	Revision   string
	Truncated  bool
	LineStart  int
	LineEnd    int
	TotalLines int
	TotalBytes int
	Operation  types.WorkspaceOperation
}

func (s *localWorkspace) Read(ctx context.Context, req ReadRequest) (ReadResult, error) {
	start := time.Now().UTC()
	// A virtual path names a file inside the binary, so it is answered before
	// the workspace is asked anything: there is no disk file to resolve, and
	// the caller's restriction is not consulted — it exists to keep one owner's
	// private tree away from another caller, and the built-in text has no owner.
	if rel, ok := builtin.ResolveSkillPath(req.Path); ok {
		return readBuiltinFile(ctx, req, rel, start)
	}
	fullPath, relative, err := s.resolve(req.Path)
	if err != nil {
		return ReadResult{}, err
	}
	// The denial is checked on the *resolved* relative path, after symlink
	// resolution, not on req.Path. A request naming "link/private.md" where
	// "link" points into a denied directory must be denied too, and only the
	// resolved form can see that. Reading the file first and filtering the
	// result would already have opened it.
	if !filepath.IsAbs(relative) && !req.Restrict.permits(relative) {
		// Not "denied" and not "not found": the first would confirm that the
		// path exists, the second sends the reader looking for a typo. This one
		// says the path is beyond what this tool reads — true either way — and
		// points at the tools that can.
		return ReadResult{}, fmt.Errorf("%w: %s", ErrPathNotReadable, relative)
	}
	// Bounded read: os.ReadFile loads the whole file into memory before any
	// limit applies, so reading a multi-GB log (or a device node) OOMed the
	// engine. Read up to hardReadLimit and let the existing truncation report
	// the rest; TotalBytes still reports the real size from the file stat.
	info, statErr := os.Stat(fullPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return ReadResult{}, fmt.Errorf("%w: %s", ErrFileNotFound, relative)
		}
		return ReadResult{}, statErr
	}
	if info.IsDir() {
		return ReadResult{}, fmt.Errorf("%w: %s is a directory", ErrFileNotFound, relative)
	}
	data, readErr := readBounded(fullPath, hardReadLimitBytes)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return ReadResult{}, fmt.Errorf("%w: %s", ErrFileNotFound, relative)
		}
		return ReadResult{}, readErr
	}
	revision := revisionOf(data)
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultReadMaxBytes
	}
	content, lineStart, lineEnd, truncated, err := selectReadContent(
		string(data),
		req.LineStart,
		req.LineEnd,
		maxBytes,
	)
	if err != nil {
		return ReadResult{}, err
	}
	// A file larger than the bounded read is truncated by definition, even when
	// the requested window fits inside what was read.
	if int64(len(data)) < info.Size() {
		truncated = true
	}
	return ReadResult{
		Content:    content,
		Revision:   revision,
		Truncated:  truncated,
		LineStart:  lineStart,
		LineEnd:    lineEnd,
		TotalLines: countLines(string(data)),
		TotalBytes: int(info.Size()),
		Operation: types.WorkspaceOperation{
			OperationID: newOperationID(),
			TurnID:      req.TurnID,
			Kind:        "read",
			Path:        relative,
			Revision:    revision,
			Lines:       []int{lineStart, lineEnd},
			Excerpt:     content,
			Truncated:   truncated,
			Summary:     fmt.Sprintf("read %s", relative),
			StartedAt:   start,
			FinishedAt:  time.Now().UTC(),
		},
	}, contextErr(ctx)
}

// readBuiltinFile serves a read from the embedded skill tree.
//
// It shares the windowing, truncation and revision logic with a disk read so a
// caller cannot tell the two apart apart from where the bytes came from: the
// built-in text is a file like any other as far as the model is concerned, it
// just happens to ship inside the binary.
func readBuiltinFile(ctx context.Context, req ReadRequest, rel string, start time.Time) (ReadResult, error) {
	data, ok := builtin.SkillFile(rel)
	if !ok {
		return ReadResult{}, fmt.Errorf("%w: %s", ErrFileNotFound, req.Path)
	}
	revision := revisionOf(data)
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultReadMaxBytes
	}
	content, lineStart, lineEnd, truncated, err := selectReadContent(
		string(data),
		req.LineStart,
		req.LineEnd,
		maxBytes,
	)
	if err != nil {
		return ReadResult{}, err
	}
	return ReadResult{
		Content:    content,
		Revision:   revision,
		Truncated:  truncated,
		LineStart:  lineStart,
		LineEnd:    lineEnd,
		TotalLines: countLines(string(data)),
		TotalBytes: len(data),
		Operation: types.WorkspaceOperation{
			OperationID: newOperationID(),
			TurnID:      req.TurnID,
			Kind:        "read",
			Path:        req.Path,
			Revision:    revision,
			Lines:       []int{lineStart, lineEnd},
			Excerpt:     content,
			Truncated:   truncated,
			Summary:     fmt.Sprintf("read %s", req.Path),
			StartedAt:   start,
			FinishedAt:  time.Now().UTC(),
		},
	}, contextErr(ctx)
}

type WriteRequest struct {
	TurnID       string
	Path         string
	Content      string
	BaseRevision string
	Mode         string
	OldText      string
	NewText      string
	// Restrict is the caller's path restriction. See restrict.go. It is
	// checked on the resolved path before anything is read or written, and
	// it covers every mode — see localWorkspace.Write for why the check
	// cannot be attached to one mode without leaving the others open.
	Restrict Restriction
}

type WriteResult struct {
	Revision     string
	Mode         string
	ChangedBytes int
	MatchedCount int
	Operation    types.WorkspaceOperation
}

func (s *localWorkspace) Write(ctx context.Context, req WriteRequest) (WriteResult, error) {
	start := time.Now().UTC()
	fullPath, relative, err := s.resolve(req.Path)
	if err != nil {
		return WriteResult{}, err
	}
	// Same resolved-path check as Read, same position: before the file is
	// touched. It deliberately runs before the mode switch, so create,
	// replace and edit are all covered by this one call — a check placed
	// inside one branch is a check the other branches do not have.
	//
	// # Why a denied write is refused loudly, not silently skipped
	//
	// The read side reports denial as absence, so that a caller cannot use
	// the error to learn that a file exists. That reasoning does not carry
	// over to writes, because the two failures look different to the one
	// party who matters — the model. A denied read returns nothing, which
	// reads as "no results" and prompts another attempt. A denied write that
	// returned success would report a file as changed when nothing on disk
	// moved, and the model would build its next steps on a file that does
	// not exist. There is also nothing left to hide here: the caller already
	// named the path, so refusing it discloses nothing it did not supply.
	//
	// ErrPathNotReadable rather than ErrFileNotFound: the read and write sides
	// answer the same question, and the answer a caller needs is "this tool
	// does not write there", not "no such file" — the latter sends it looking
	// for a spelling mistake instead of at the tool that owns the path.
	if filepath.IsAbs(relative) {
		// Read-only extension: the path is inside a configured read root, and
		// a read root never becomes writable. Refused loudly for the reason in
		// the comment above — a silent skip would let the model build on a file
		// that was never written.
		return WriteResult{}, fmt.Errorf("%w: %s (read-only root)", ErrPathOutsideWorkspace, relative)
	}
	if !req.Restrict.permitsWrite(relative) {
		return WriteResult{}, fmt.Errorf("%w: %s", ErrPathNotReadable, relative)
	}
	if err := contextErr(ctx); err != nil {
		return WriteResult{}, err
	}

	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "replace"
	}
	switch mode {
	case "create", "replace", "edit":
	default:
		return WriteResult{}, fmt.Errorf("unsupported write mode %q", mode)
	}

	current, readErr := os.ReadFile(fullPath)
	exists := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return WriteResult{}, readErr
	}
	fileMode := os.FileMode(0644)
	if exists {
		if info, statErr := os.Stat(fullPath); statErr == nil {
			fileMode = info.Mode().Perm()
		} else {
			return WriteResult{}, statErr
		}
	}
	currentRevision := revisionOf(current)
	if mode == "create" && exists {
		return WriteResult{}, fmt.Errorf("%w: %s", ErrFileExists, relative)
	}
	if mode == "edit" {
		if !exists {
			return WriteResult{}, fmt.Errorf("%w: %s", ErrFileNotFound, relative)
		}
		if req.OldText == "" {
			return WriteResult{}, errors.New("old_text is required for edit mode")
		}
		if req.BaseRevision == "" {
			return WriteResult{}, errors.New("base_revision is required for edit mode: Read the file first and pass the revision it returns, or use mode \"replace\"")
		}
		if req.BaseRevision != currentRevision {
			return WriteResult{}, fmt.Errorf("%w: %s", ErrRevisionConflict, relative)
		}
		matched := strings.Count(string(current), req.OldText)
		if matched == 0 {
			return WriteResult{}, fmt.Errorf("%w: %s", ErrEditTargetNotFound, relative)
		}
		if matched != 1 {
			return WriteResult{}, fmt.Errorf("%w: %s (matched %d times)", ErrEditTargetAmbiguous, relative, matched)
		}
		req.Content = strings.Replace(string(current), req.OldText, req.NewText, 1)
	} else if req.BaseRevision != "" && req.BaseRevision != currentRevision {
		return WriteResult{}, fmt.Errorf("%w: %s", ErrRevisionConflict, relative)
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
		return WriteResult{}, err
	}
	if err := atomicWriteFile(fullPath, []byte(req.Content), fileMode); err != nil {
		return WriteResult{}, err
	}

	revision := revisionOf([]byte(req.Content))
	return WriteResult{
		Revision:     revision,
		Mode:         mode,
		ChangedBytes: len(req.Content),
		MatchedCount: func() int {
			if mode == "edit" {
				return 1
			}
			return 0
		}(),
		Operation: types.WorkspaceOperation{
			OperationID:  newOperationID(),
			TurnID:       req.TurnID,
			Kind:         "write",
			Path:         relative,
			Revision:     revision,
			BaseRevision: req.BaseRevision,
			Excerpt:      truncateText(req.Content, 4096),
			Summary:      fmt.Sprintf("write %s (%s)", relative, mode),
			StartedAt:    start,
			FinishedAt:   time.Now().UTC(),
		},
	}, nil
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

func (s *localWorkspace) Glob(pattern string) ([]string, error) {
	return s.GlobWithOptions(context.Background(), GlobRequest{Pattern: pattern})
}

type GlobRequest struct {
	TurnID      string
	Pattern     string
	MaxResults  int
	IncludeDirs bool
	// Restrict is the caller's path restriction. See restrict.go.
	Restrict Restriction
}

func (s *localWorkspace) GlobWithOptions(ctx context.Context, req GlobRequest) ([]string, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	pattern := strings.TrimSpace(req.Pattern)
	if strings.TrimSpace(pattern) == "" {
		return nil, errors.New("glob pattern is required")
	}
	if filepath.IsAbs(pattern) {
		return nil, fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, pattern)
	}
	matcher, err := compileGlob(pattern)
	if err != nil {
		return nil, err
	}
	var matches []string
	maxResults := req.MaxResults
	if maxResults <= 0 {
		maxResults = DefaultGlobMaxResults
	}
	err = filepath.WalkDir(s.root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := contextErr(ctx); err != nil {
			return err
		}
		relative, relErr := filepath.Rel(s.root, path)
		if relErr != nil {
			return relErr
		}
		relative = filepath.ToSlash(relative)
		if relative == "." {
			return nil
		}
		if entry.IsDir() && isDefaultExcludedDir(relative) {
			return filepath.SkipDir
		}
		// Prune a denied directory instead of merely dropping its matches:
		// walking into it would still read every entry's name, and a walk
		// that visits a tree it will never return cannot be distinguished
		// from one that never saw it — the cheap correct thing is to not
		// descend at all. permits covers files too, so this one check
		// handles both; a directory that is allowed back (a caller's own
		// private tree, see Restriction) is not pruned.
		if !filepath.IsAbs(relative) && !req.Restrict.permits(relative) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() && !req.IncludeDirs {
			return nil
		}
		if matcher.MatchString(relative) {
			matches = append(matches, relative)
			if len(matches) >= maxResults {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return nil, err
	}
	sort.Strings(matches)
	return matches, nil
}

type SearchRequest struct {
	TurnID       string
	Pattern      string
	Path         string
	Include      string
	Regex        bool
	IgnoreCase   bool
	MaxResults   int
	MaxChars     int
	MaxFileBytes int
	// Restrict is the caller's path restriction. See restrict.go. It applies
	// to every file the walk would return, not only to Path: searching from
	// the workspace root must not surface a restricted file further down the
	// tree.
	Restrict Restriction
}

type SearchMatch struct {
	Path    string
	Line    int
	Content string
}

type SearchResult struct {
	Matches   []SearchMatch
	Truncated bool
	Operation types.WorkspaceOperation
}

// displayPath converts a walk-relative path back into a path relative to the
// workspace root as the caller supplied it. The permission decision must use
// the resolved base (symlinks followed), but the paths a model sees should be
// the ones it can address in its next tool call — which are relative to the
// root as configured, not as resolved.
func displayPath(configuredRoot, resolvedBase, rel string) string {
	if rel == "." {
		return rel
	}
	absolute := filepath.Join(resolvedBase, filepath.FromSlash(rel))
	// configuredRoot may itself contain a symlink (/tmp -> /private/tmp on
	// macOS), in which case Rel against the raw spelling fails or produces a
	// ".."-prefixed path the caller cannot address. Resolve it first; when the
	// root cannot be resolved, fall back to the raw form.
	configured, err := filepath.EvalSymlinks(configuredRoot)
	if err != nil {
		configured = configuredRoot
	}
	display, err := filepath.Rel(configured, absolute)
	if err != nil || display == ".." || strings.HasPrefix(display, ".."+string(filepath.Separator)) {
		return rel
	}
	return filepath.ToSlash(display)
}

func (s *localWorkspace) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	if strings.TrimSpace(req.Pattern) == "" {
		return SearchResult{}, errors.New("search pattern is required")
	}
	rootPath := req.Path
	if rootPath == "" {
		rootPath = "."
	}
	fullPath, relativeRoot, err := s.resolve(rootPath)
	if err != nil {
		return SearchResult{}, err
	}
	// A search rooted inside a denied tree returns an empty result, not an
	// error: the walk below is relative to that root, so every path it sees
	// looks allowed ("secret.md", not "agents/b/knowledge/secret.md") and a
	// per-file check could never catch it. Refusing here would also turn the
	// whole turn into a failure for what is just a restrictive search.
	if !filepath.IsAbs(relativeRoot) && !req.Restrict.permits(relativeRoot) {
		return SearchResult{}, nil
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		return SearchResult{}, err
	}
	// The walk base has to share fullPath's symlink resolution (see the
	// comment inside visit).
	walkBase, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		return SearchResult{}, err
	}

	var matcher *regexp.Regexp
	pattern := req.Pattern
	if req.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	if req.Regex {
		matcher, err = regexp.Compile(pattern)
		if err != nil {
			return SearchResult{}, regexError(err)
		}
	}
	start := time.Now().UTC()
	result := SearchResult{}
	usedChars := 0
	maxResults := req.MaxResults
	if maxResults <= 0 {
		maxResults = DefaultSearchMaxResults
	}
	maxChars := req.MaxChars
	if maxChars <= 0 {
		maxChars = DefaultSearchMaxChars
	}
	maxFileBytes := req.MaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultSearchMaxBytes
	}
	visit := func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := contextErr(ctx); err != nil {
			return err
		}
		// Rel against the RESOLVED root, not s.root: fullPath came from
		// resolve, which has already followed symlinks, so on a system where
		// the workspace root itself contains a symlink (/tmp -> /private/tmp
		// on macOS) Rel(s.root, path) yields a ".."-prefixed path that no
		// prefix rule can match — and the walk below would have leaked every
		// private file. See TestGrepSearchesKnowledgeBodies.
		relative, err := filepath.Rel(walkBase, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if isDefaultExcludedDir(relative) {
				return filepath.SkipDir
			}
			// Prune a denied directory so its files are never opened. The
			// same check covers files below, but a directory prefix denial
			// has to be caught here — otherwise every file inside it is
			// read from disk before being discarded, which is both wasteful
			// and one refactor away from returning what it just read.
			// No IsAbs guard: a walk that started outside the workspace was
			// rejected by permitsReadRoot before it began.
			if !req.Restrict.permits(relative) {
				return filepath.SkipDir
			}
			return nil
		}
		if !req.Restrict.permits(relative) {
			return nil
		}
		if req.Include != "" {
			matched, matchErr := filepath.Match(req.Include, filepath.Base(relative))
			if matchErr != nil {
				return matchErr
			}
			if !matched {
				return nil
			}
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() > int64(maxFileBytes) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		for lineNo, line := range splitLinesForWorkspace(string(data)) {
			matched := false
			if matcher != nil {
				matched = matcher.MatchString(line)
			} else if req.IgnoreCase {
				matched = strings.Contains(strings.ToLower(line), strings.ToLower(req.Pattern))
			} else {
				matched = strings.Contains(line, req.Pattern)
			}
			if !matched {
				continue
			}
			formattedSize := len(relative) + len(line) + 32
			if usedChars+formattedSize > maxChars {
				result.Truncated = true
				return filepath.SkipAll
			}
			result.Matches = append(result.Matches, SearchMatch{Path: displayPath(s.root, walkBase, relative), Line: lineNo + 1, Content: line})
			usedChars += formattedSize
			if len(result.Matches) >= maxResults {
				result.Truncated = true
				return filepath.SkipAll
			}
		}
		return nil
	}
	if info.IsDir() {
		err = filepath.WalkDir(fullPath, visit)
	} else {
		err = visit(fullPath, dirEntryInfo{info}, nil)
	}
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return SearchResult{}, err
	}
	result.Operation = types.WorkspaceOperation{
		OperationID: newOperationID(),
		TurnID:      req.TurnID,
		Kind:        "search",
		Path:        relativeRoot,
		Summary:     fmt.Sprintf("search %s in %s", req.Pattern, relativeRoot),
		Truncated:   result.Truncated,
		StartedAt:   start,
		FinishedAt:  time.Now().UTC(),
	}
	return result, nil
}

func (s *localWorkspace) resolve(path string) (string, string, error) {
	if strings.TrimSpace(path) == "" {
		return "", "", errors.New("workspace path is required")
	}
	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(s.root, candidate)
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return "", "", err
	}
	clean := filepath.Clean(absolute)
	// Resolve symlinks here, not just as a "did it escape" check: the denial
	// rule downstream matches path prefixes, and a link inside the workspace
	// whose target is a denied directory would otherwise pass under its own
	// name ("link/private.md" is not under ".agents/agents"), while the actual
	// open() followed the link. Returning the resolved path keeps the permission
	// decision and the IO on the same file.
	// grantExternal resolves the candidate past symlinks and reports whether a
	// read-only root covers it. The comparison must happen in resolved space:
	// roots are stored resolved, while the raw candidate keeps whatever symlink
	// spelling the caller used (on macOS /tmp is /private/tmp), so comparing
	// the raw form always misses.
	grantExternal := func() bool {
		external, extErr := resolveSymlinksDeepest(clean)
		return extErr == nil && s.permitsReadRoot(external)
	}
	resolved, err := s.resolveWithinWorkspace(clean)
	if err != nil {
		// grantExternal resolves the candidate past symlinks and reports
		// whether a read-only root covers it. The comparison must happen in
		// resolved space: roots are stored resolved, while the raw candidate
		// keeps whatever symlink spelling the caller used (on macOS /tmp is
		// /private/tmp), so comparing the raw form always misses.
		grantExternal := func() bool {
			external, extErr := resolveSymlinksDeepest(clean)
			return extErr == nil && s.permitsReadRoot(external)
		}
		if !grantExternal() {
			return "", "", err
		}
		// Outside the workspace but inside a configured read-only root. The
		// trick below: return the absolute path as "relative". Callers treat a
		// leading separator as the external marker and must refuse writes.
		external, externalErr := resolveSymlinksDeepest(clean)
		if externalErr != nil {
			return "", "", externalErr
		}
		return external, external, nil
	}
	root, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return "", "", err
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		if !grantExternal() {
			return "", "", fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, path)
		}
		// Granted: return the resolved absolute path as the "relative" form,
		// the same external-marker convention the read-root branch above uses.
		external, externalErr := resolveSymlinksDeepest(resolved)
		if externalErr != nil {
			return "", "", externalErr
		}
		return external, external, nil
	}
	return resolved, filepath.ToSlash(relative), nil
}

// resolveWithinWorkspace returns path with every symlink resolved, and reports
// an error when the result leaves the workspace.
//
// A path that does not exist yet (a Write creating a file) is resolved as far as
// it goes: the deepest existing ancestor is resolved and the missing tail is
// appended, so a new file cannot be placed through a link that points outside.
func (s *localWorkspace) resolveWithinWorkspace(path string) (string, error) {
	root, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return "", err
	}
	existing := path
	var missing []string
	for {
		if _, statErr := os.Lstat(existing); statErr == nil {
			break
		} else if !os.IsNotExist(statErr) {
			return "", statErr
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, path)
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	for _, segment := range missing {
		resolved = filepath.Join(resolved, segment)
	}
	relative, err := filepath.Rel(root, filepath.Clean(resolved))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, path)
	}
	return filepath.Clean(resolved), nil
}

// resolveSymlinksDeepest resolves every symlink in path, tolerating a tail that
// does not exist yet: the deepest existing ancestor is resolved and the missing
// segments are appended. It performs no containment check — callers decide what
// the result is allowed to be.
func resolveSymlinksDeepest(path string) (string, error) {
	existing := path
	var missing []string
	for {
		if _, statErr := os.Lstat(existing); statErr == nil {
			break
		} else if !os.IsNotExist(statErr) {
			return "", statErr
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, path)
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	for _, segment := range missing {
		resolved = filepath.Join(resolved, segment)
	}
	return filepath.Clean(resolved), nil
}

func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func truncateText(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	text = text[:maxBytes]
	for len(text) > 0 && !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text + "…"
}

func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".heron-write-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}

func countLines(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		return len(lines) - 1
	}
	return len(lines)
}

func splitLinesForWorkspace(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func selectReadContent(text string, start, end, maxBytes int) (string, int, int, bool, error) {
	lines := splitLinesForWorkspace(text)
	if len(lines) == 0 {
		return "", 1, 0, false, nil
	}
	if start <= 0 {
		start = 1
	}
	if end <= 0 || end > len(lines) {
		end = len(lines)
	}
	if start > end || start > len(lines) {
		return "", 0, 0, false, fmt.Errorf("invalid line range %d-%d", start, end)
	}
	content := ""
	if start == 1 && end == len(lines) {
		content = text
	} else {
		content = strings.Join(lines[start-1:end], "\n")
		if end < len(lines) || strings.HasSuffix(text, "\n") {
			content += "\n"
		}
	}
	truncated := false
	if maxBytes > 0 && len(content) > maxBytes {
		content = content[:maxBytes]
		for len(content) > 0 && !utf8.ValidString(content) {
			content = content[:len(content)-1]
		}
		truncated = true
	}
	return content, start, end, truncated, nil
}

// isDefaultExcludedDir reports whether a directory is build output that a
// search should not descend into.
//
// Path shape matters, not just the name: excluding every directory called
// "build" anywhere in the tree also hid real source, e.g. a Go package at
// src/build/ or a doc directory named target/. Only the root-level form is
// trusted ("build/", "dist/", "target/"); a nested "frontend/dist" is searched
// too. That costs some noise but never hides source, which is the trade the
// other way round was getting wrong. .git and node_modules are excluded at any
// depth: neither is ever source.
func isDefaultExcludedDir(relative string) bool {
	cleaned := filepath.Clean(relative)
	base := filepath.Base(cleaned)
	switch base {
	case ".git", "node_modules":
		return true
	case "dist", "build", "target":
		return directoryDepth(cleaned) == 1
	default:
		return false
	}
}

// directoryDepth counts the segments in a workspace-relative directory path.
func directoryDepth(relative string) int {
	cleaned := filepath.Clean(relative)
	if cleaned == "." || cleaned == string(filepath.Separator) || cleaned == "" {
		return 0
	}
	return len(strings.Split(filepath.ToSlash(cleaned), "/"))
}

func compileGlob(pattern string) (*regexp.Regexp, error) {
	pattern = filepath.ToSlash(pattern)
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, fmt.Errorf("invalid glob pattern: %w", err)
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '.', '+', '(', ')', '^', '$', '|', '{', '}', '\\':
			b.WriteByte('\\')
			b.WriteByte(pattern[i])
		default:
			b.WriteByte(pattern[i])
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// outputCallback forwards shell output chunks to a streaming sink while the
// command is still running. It copies the bytes: the caller may keep them
// after the writer returns.
type outputCallback struct {
	stream string
	sink   func(stream string, chunk []byte)
}

func (w outputCallback) Write(p []byte) (int, error) {
	if len(p) > 0 && w.sink != nil {
		chunk := append([]byte(nil), p...)
		w.sink(w.stream, chunk)
	}
	return len(p), nil
}

type limitedBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buffer.Write(p)
	}
	remaining := b.limit - b.buffer.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.truncated = true
		_, err := b.buffer.Write(p[:remaining])
		return len(p), err
	}
	return b.buffer.Write(p)
}

func (b *limitedBuffer) String() string {
	return b.buffer.String()
}

type dirEntryInfo struct{ os.FileInfo }

func (d dirEntryInfo) Type() os.FileMode          { return d.Mode().Type() }
func (d dirEntryInfo) Info() (os.FileInfo, error) { return d.FileInfo, nil }

func newOperationID() string {
	return fmt.Sprintf("wo_%d", time.Now().UnixNano())
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

// readBounded reads at most limit bytes from path. It replaces os.ReadFile in
// the Read path, where the whole file used to be loaded before any max_bytes
// applied.
func readBounded(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// regexError wraps a regexp.Compile failure. Go regexp is RE2, so a pattern
// written in PCRE style (lookahead, backreference) fails here and the compile
// message alone does not say what to change; the hint names the limit so the
// next attempt rewrites the pattern instead of retrying it.
func regexError(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "Perl syntax") || strings.Contains(msg, "backreference") || strings.Contains(msg, "lookahead") {
		return fmt.Errorf("invalid search regex: %w (Go regexp is RE2: no lookahead, lookbehind or backreferences; rewrite the pattern or filter with Bash)", err)
	}
	return fmt.Errorf("invalid search regex: %w", err)
}
