package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/builtin"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
		// Outside the workspace root. A configured write root is resolved and
		// written like any workspace path; anything else out there — a read
		// root included — is refused loudly for the reason in the comment
		// above: a silent skip would let the model build on a file that was
		// never written.
		if !s.permitsWriteRoot(relative) {
			return WriteResult{}, fmt.Errorf("%w: %s (read-only root)", ErrPathOutsideWorkspace, relative)
		}
	} else if !req.Restrict.permitsWrite(relative) {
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
