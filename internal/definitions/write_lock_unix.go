//go:build !windows

package definitions

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireWriteLock takes the cross-process write lock for a config root and
// returns its release function.
//
// The in-process Writer.mu only serializes callers in this process: a second
// process on the same workspace (--serve plus a CLI run, two servers) would
// still interleave its read-modify-write with this one. An advisory flock on a
// file under the data directory (which the file tools cannot reach) makes the
// two serialize instead. The lock file itself is never deleted: unlinking a
// flock target lets a waiter lock an orphaned inode while a new process locks
// a fresh one.
func acquireWriteLock(root string) (func(), error) {
	lockPath := filepath.Join(root, "data", ".write.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("create write lock directory: %w", err)
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open write lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("acquire write lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
