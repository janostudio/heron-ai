//go:build windows

package agent

// processAlive cannot verify a pid on Windows without opening the process. It
// reports false, so recovery keeps failing tasks it cannot prove are alive
// rather than leaving an interrupted task running forever.
func processAlive(pid int) bool {
	return false
}
