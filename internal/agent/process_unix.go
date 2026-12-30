//go:build !windows

package agent

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid names a live process on this host. Signal 0
// performs the existence and permission check without delivering anything.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
