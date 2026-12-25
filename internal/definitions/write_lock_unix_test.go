//go:build !windows

package definitions

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// The cross-process write lock is exclusive: a second holder cannot take it
// while the first one is held, and releasing lets the next one in.
func TestAcquireWriteLockIsExclusive(t *testing.T) {
	root := t.TempDir()
	release, err := acquireWriteLock(root)
	require.NoError(t, err)

	lockPath := filepath.Join(root, "data", ".write.lock")
	probe, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer probe.Close()
	err = syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	require.Error(t, err, "a held lock must block a second holder")

	release()
	err = syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	require.NoError(t, err, "releasing must let the next holder in")
	_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
}

// The cron write path does not go through Writer.apply, so it must take the
// same write lock on its own: the lock file lives under .agents/data.
func TestCronWritePathTakesWriteLock(t *testing.T) {
	f := newFixture(t)
	// No crons dir yet; CreateCron creates crons/ and the lock under data/.
	_, err := f.writer(t).CreateCron(ctx(), types.CronSpec{
		Expr:   "0 0 9 * * *",
		Prompt: "daily check",
	})
	require.NoError(t, err)
	_, statErr := os.Stat(filepath.Join(f.root, "data", ".write.lock"))
	require.NoError(t, statErr, "the cron write path must take the cross-process write lock")
}
