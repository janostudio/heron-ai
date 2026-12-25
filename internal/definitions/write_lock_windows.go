//go:build windows

package definitions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// writeLockStaleAfter is how old a lock file may be before a crashed process's
// leftover is treated as abandoned. A real apply is a tree copy plus renames.
const writeLockStaleAfter = 2 * time.Minute

// acquireWriteLock takes the cross-process write lock for a config root and
// returns its release function.
//
// Windows has no flock, so this is an exclusive-create lock file with a short
// wait: a contender polls until the current holder releases it, and a lock
// older than writeLockStaleAfter is treated as left behind by a crashed
// process and replaced.
func acquireWriteLock(root string) (func(), error) {
	lockPath := filepath.Join(root, "data", ".write.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("create write lock directory: %w", err)
	}
	deadline := time.Now().Add(writeLockStaleAfter)
	for {
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = file.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("acquire write lock: %w", err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > writeLockStaleAfter {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, errors.New("timed out waiting for the config write lock")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
