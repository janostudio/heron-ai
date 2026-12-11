package skillsync

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// PruneResult lists what a prune pass did.
type PruneResult struct {
	// Removed: the copy was byte for byte what the engine ships, so it only
	// duplicated the built-in definition and kept it frozen at an old version.
	Removed []string
	// Kept: the copy differs from the shipped one. It is the reader's version
	// and still wins at load time.
	Kept []string
}

// Prune deletes workspace copies of built-in definitions that are identical to
// what the engine ships.
//
// Agents and Teams load from the binary, so a copy adds nothing — except a way
// for an upgrade to not take effect, which is exactly what happened when these
// were copied by hand. Skills are different and deliberately not handled here:
// the prompt carries a Skill's path, not its body, and the model reads the file
// with Read. A Skill that exists only inside the binary cannot be read.
func Prune(workspaceRoot, kind string, source fs.FS) (PruneResult, error) {
	var result PruneResult
	entries, err := fs.ReadDir(source, ".")
	if err != nil {
		return result, err
	}
	target := filepath.Join(workspaceRoot, ".agents", kind)

	for _, entry := range entries {
		local := filepath.Join(target, entry.Name())
		info, statErr := os.Stat(local)
		if statErr != nil {
			continue
		}
		same := false
		if entry.IsDir() != info.IsDir() {
			same = false
		} else if info.IsDir() {
			same = sameDirectory(source, entry.Name(), local)
		} else {
			same = sameFile(source, entry.Name(), local)
		}
		if !same {
			result.Kept = append(result.Kept, kind+"/"+entry.Name())
			continue
		}
		if err := os.RemoveAll(local); err != nil {
			result.Kept = append(result.Kept, kind+"/"+entry.Name())
			continue
		}
		result.Removed = append(result.Removed, kind+"/"+entry.Name())
		removeEmptyDirs(filepath.Dir(local), target)
	}

	// The stamp described copies that no longer exist.
	_ = os.Remove(filepath.Join(target, StampName(kind)))

	sort.Strings(result.Removed)
	sort.Strings(result.Kept)
	return result, nil
}

// sameDirectory reports whether the two trees hold the same files with the same
// content. A file only on disk means the reader added something: that is an edit.
func sameDirectory(source fs.FS, name, local string) bool {
	var embedded int
	match := true
	_ = fs.WalkDir(source, name, func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			match = false
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		embedded++
		candidate := filepath.Join(filepath.Dir(local), filepath.FromSlash(rel))
		if !sameFile(source, rel, candidate) {
			match = false
			return fs.SkipAll
		}
		return nil
	})
	if !match {
		return false
	}
	onDisk := 0
	_ = filepath.WalkDir(local, func(_ string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			match = false
			return walkErr
		}
		if !entry.IsDir() {
			onDisk++
		}
		return nil
	})
	return match && embedded == onDisk
}

func sameFile(source fs.FS, rel, local string) bool {
	shipped, err := fs.ReadFile(source, rel)
	if err != nil {
		return false
	}
	existing, err := os.ReadFile(local)
	if err != nil {
		return false
	}
	return string(shipped) == string(existing)
}
