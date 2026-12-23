package storage

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SessionTmpDir returns the workspace-relative temporary directory for one
// session: .agents/data/sessions/<flow_session_id>/tmp. Callers treat ""
// (invalid id) as "no temporary directory"; an empty id must never turn into
// a wildcard allow prefix.
func SessionTmpDir(sessionID string) string {
	if strings.TrimSpace(sessionID) == "" {
		return ""
	}
	dir, err := SessionArtifactDir(sessionID, "tmp")
	if err != nil {
		return ""
	}
	return dir
}

// fileStoreRooter is the part of a FileStore needed to reach the filesystem
// path behind a relative name. FileStore itself deliberately exposes only
// file-level operations; temporary cleanup removes a directory tree, which the
// concrete store can do once it reveals its root.
type fileStoreRooter interface {
	Root() string
}

// EnsureSessionTmp creates the session's temporary directory under root and
// returns the absolute path. root is the workspace root (Workspace.Root()).
// An empty return means no directory was created: empty sessionID, no root, or
// the mkdir failed.
func EnsureSessionTmp(root, sessionID string) string {
	relative := SessionTmpDir(sessionID)
	if relative == "" || root == "" {
		return ""
	}
	full := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(full, 0o700); err != nil {
		return ""
	}
	return full
}

// RemoveSessionTmp deletes one session's temporary directory. It is idempotent
// and best effort: a missing directory is success, and a store without a
// filesystem root (an in-memory test double) is a no-op.
func RemoveSessionTmp(fs FileStore, sessionID string) error {
	if fs == nil {
		return nil
	}
	rooted, ok := fs.(fileStoreRooter)
	if !ok {
		return nil
	}
	relative := SessionTmpDir(sessionID)
	if relative == "" || rooted.Root() == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(rooted.Root(), filepath.FromSlash(relative)))
}

// PruneSessionTmp removes session temporary directories whose last
// modification is older than ttl. It walks the sessions tree because each
// session keeps its temporary directory beside its own artifacts.
func PruneSessionTmp(fs FileStore, ttl time.Duration, now time.Time) error {
	if fs == nil || ttl <= 0 {
		return nil
	}
	rooted, ok := fs.(fileStoreRooter)
	if !ok || rooted.Root() == "" {
		return nil
	}
	sessionsDir := filepath.Join(rooted.Root(), ".agents", "data", "sessions")
	entries, err := os.ReadDir(sessionsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(sessionsDir, entry.Name(), "tmp")
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() || now.Sub(info.ModTime()) <= ttl {
			continue
		}
		_ = os.RemoveAll(dir)
	}
	return nil
}
