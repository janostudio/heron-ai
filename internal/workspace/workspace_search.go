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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/pkg/types"
)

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
