package knowledge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// digestLockStaleAfter is how old a lock file may be before it is treated as
// left over by a crashed process. A real run is far shorter than this.
const digestLockStaleAfter = 30 * time.Minute

// acquireDigestLockFile takes a cross-process lock under the workspace data
// directory. It complements the service mutex: two processes sharing one
// workspace would otherwise both read the same checkpoint and pay the summary
// call twice. A filesystem that does not expose a root falls back to the
// in-process mutex alone.
func (s *DigestService) acquireDigestLockFile() (func(), error) {
	rootProvider, ok := s.files.(interface{ Root() string })
	if !ok {
		return func() {}, nil
	}
	base := rootProvider.Root()
	if base == "" {
		return func() {}, nil
	}
	return acquireLockFile(filepath.Join(base, ".agents", "data", "knowledge-digest.lock"))
}

// acquireLockFile creates path exclusively and returns a release function. An
// existing lock younger than digestLockStaleAfter reports ErrDigestBusy; an
// older one is removed and retried once.
func acquireLockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create knowledge digest lock directory: %w", err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			token := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
			_, _ = fmt.Fprintln(file, token)
			_ = file.Close()
			release := func() {
				// Only remove the lock this call created: stale recovery may have
				// replaced it with a successor's lock in the meantime.
				data, readErr := os.ReadFile(path)
				if readErr != nil {
					return
				}
				if strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0]) == token {
					_ = os.Remove(path)
				}
			}
			return release, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("acquire knowledge digest lock: %w", err)
		}
		info, statErr := os.Stat(path)
		if statErr == nil && time.Since(info.ModTime()) > digestLockStaleAfter {
			_ = os.Remove(path)
			continue
		}
		return nil, ErrDigestBusy
	}
	return nil, ErrDigestBusy
}
