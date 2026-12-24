package evalrun

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// resolveCodeCommit returns git HEAD and whether tracked or untracked files
// differ from it. The binary is usually built without -ldflags, so the
// checkout the eval runs from is the only reliable source; the first
// directory that is a git worktree wins.
func resolveCodeCommit(dirs ...string) (string, bool) {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		if err != nil {
			continue
		}
		commit := strings.TrimSpace(string(out))
		if commit == "" {
			continue
		}
		status, statusErr := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
		dirty := statusErr == nil && strings.TrimSpace(string(status)) != ""
		return commit, dirty
	}
	return "", false
}

// hashCaseSet digests every file under the cases and scaffolds roots. Paths are
// recorded relative to their root so the same case set hashes alike no matter
// where the checkout lives.
func hashCaseSet(casesDir, scaffoldsRoot string) string {
	digest := sha256.New()
	writeTree := func(root, prefix string) {
		if root == "" {
			return
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return
		}
		var files []string
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return nil
			}
			files = append(files, path)
			return nil
		})
		sort.Strings(files)
		for _, path := range files {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			header := fmt.Sprintf("%s/%s\x00%d\x00", prefix, filepath.ToSlash(rel), len(raw))
			digest.Write([]byte(header))
			digest.Write(raw)
			digest.Write([]byte{0})
		}
	}
	writeTree(casesDir, "cases")
	writeTree(scaffoldsRoot, "scaffolds")
	return hex.EncodeToString(digest.Sum(nil))
}

func shortDigest(value string) string {
	if len(value) > 12 {
		return value[:12]
	}
	return value
}
