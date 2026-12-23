package storage

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// NoSessionScope is the directory name used for artifacts produced without a
// FlowSessionID (for example a bare Agent run in a test or a one-shot caller).
// Real flow session ids are generated ids, so this name cannot collide with
// one; a directory without a flow log is ignored by the session list.
const NoSessionScope = "_nosession"

// SessionDirectory returns the workspace-relative directory holding one Flow
// session's logs. It validates sessionID as a single path segment so callers
// can hand the result to a filesystem operation safely.
func SessionDirectory(sessionID string) (string, error) {
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return "", err
	}
	return path.Join(".agents/data/sessions", sessionID), nil
}

// SessionArtifactDir returns the workspace-relative directory for one kind of
// derived artifact inside a session's tree:
//   - "transcripts"
//   - "checkpoints"
//   - "tool-tasks"
//   - "tmp"
//   - "agent-state"
//
// An empty sessionID maps to NoSessionScope so a caller without a session can
// still persist its artifact without writing outside the sessions tree.
func SessionArtifactDir(sessionID, kind string) (string, error) {
	scope := strings.TrimSpace(sessionID)
	if scope == "" {
		scope = NoSessionScope
	}
	base, err := SessionDirectory(scope)
	if err != nil {
		return "", err
	}
	switch kind {
	case "transcripts", "checkpoints", "tool-tasks", "tmp", "agent-state":
	default:
		return "", os.ErrInvalid
	}
	return path.Join(base, kind), nil
}

// ValidateArtifactName rejects values that cannot safely name one file inside
// an artifact directory. Artifact ids carry ':' (transcript and turn ids), so
// this is wider than ValidatePathSegment but still forbids path separators and
// dot-only names.
func ValidateArtifactName(kind, value string) error {
	if strings.TrimSpace(value) == "" {
		return os.ErrInvalid
	}
	if len(value) > 200 || strings.ContainsAny(value, "/\\\x00") {
		return os.ErrInvalid
	}
	if strings.Trim(value, ".") == "" || strings.Contains(value, "..") {
		return os.ErrInvalid
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == ':':
		default:
			return os.ErrInvalid
		}
	}
	return nil
}

// RemoveSessionDirectory deletes a session's log directory. It is idempotent
// and a no-op for stores without a filesystem root.
func RemoveSessionDirectory(fs FileStore, sessionID string) error {
	if fs == nil {
		return nil
	}
	relative, err := SessionDirectory(sessionID)
	if err != nil {
		return err
	}
	return removeRelativeDir(fs, relative)
}

// RemoveSessionArtifactDir deletes one artifact directory (transcripts,
// checkpoints, tool-tasks, tmp, agent-state) inside a session tree. It is
// idempotent and a no-op for stores without a filesystem root.
func RemoveSessionArtifactDir(fs FileStore, sessionID, kind string) error {
	if fs == nil {
		return nil
	}
	relative, err := SessionArtifactDir(sessionID, kind)
	if err != nil {
		return err
	}
	return removeRelativeDir(fs, relative)
}

func removeRelativeDir(fs FileStore, relative string) error {
	rooted, ok := fs.(interface{ Root() string })
	if !ok || rooted.Root() == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(rooted.Root(), filepath.FromSlash(relative)))
}
