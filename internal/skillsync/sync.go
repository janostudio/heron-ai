// Package skillsync brings a workspace's copy of the built-in skills up to date
// with the engine that runs it.
//
// Skills are edited in the workspace, so the engine must not own them. But a copy
// that never updates stops describing the binary beside it, and a skill that
// documents behaviour the engine no longer has is worse than a missing one. The
// rule here follows from both: replace what the previous sync wrote and nobody
// touched, add what is missing, and leave everything a person changed alone —
// saying so, because a silently stale skill is the failure this package exists to
// prevent.
package skillsync

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Stamp is the record of what the last sync wrote. It is the only reason the
// engine can tell "this file is still mine" from "a person edited it".
type Stamp struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// Result reports what happened, so the caller can log one line instead of a
// directory listing.
type Result struct {
	Added    []string
	Updated  []string
	Skipped  []string // edited locally; left as they are
	Removed  []string // deleted upstream and untouched here
	Stamped  bool
	Disabled bool
}

func (r Result) Changed() bool { return len(r.Added)+len(r.Updated)+len(r.Removed) > 0 }

func (r Result) Summary() string {
	if r.Disabled {
		return "skill sync is disabled"
	}
	parts := []string{
		fmt.Sprintf("%d added", len(r.Added)),
		fmt.Sprintf("%d updated", len(r.Updated)),
		fmt.Sprintf("%d kept (edited locally)", len(r.Skipped)),
	}
	if len(r.Removed) > 0 {
		parts = append(parts, fmt.Sprintf("%d removed", len(r.Removed)))
	}
	return strings.Join(parts, ", ")
}

// StampName keeps one ledger per kind, beside the copies it describes.
func StampName(kind string) string { return ".builtin-" + kind + ".json" }

// Options describe one sync pass over one kind of built-in definition.
type Options struct {
	// Kind is the directory under .agents that holds the copies: skills,
	// agents or teams. It is also the key prefix in the stamp.
	Kind string
	// Force replaces copies even when they look edited. For the first run in a
	// tree written by an older engine, which has no stamp to compare against.
	Force bool
	// OnlyExisting leaves definitions the workspace never copied alone. The
	// built-in one is already what loads, so writing a copy would only create a
	// file to maintain.
	OnlyExisting bool
}

// Sync copies the built-in skills into <workspace>/.agents/skills.
//
// source is the embedded skills tree (skills/<name>/...). version identifies the
// engine build, so the stamp moves with the binary and a re-sync after an upgrade
// knows the files it wrote last time.
func Sync(workspaceRoot string, source fs.FS, version string) (Result, error) {
	return SyncWith(workspaceRoot, source, version, false)
}

// SyncWith is Sync with a migration switch.
//
// force exists for the first run in a tree written by an older engine: without a
// stamp there is no way to tell a drifted copy from an edit, and the conservative
// answer leaves the drift in place forever. An operator who knows the tree is
// unmodified asks for it once, with HERON_SKILL_SYNC=force.
func SyncWith(workspaceRoot string, source fs.FS, version string, force bool) (Result, error) {
	return SyncKind(workspaceRoot, source, version, Options{Kind: "skills", Force: force})
}

// SyncKind is SyncWith generalised to any built-in directory: skills, agents or
// teams. The rules are the same, because the question is the same for all three —
// "did the previous sync write this, and has anyone touched it since".
func SyncKind(workspaceRoot string, source fs.FS, version string, opts Options) (Result, error) {
	var result Result
	if strings.TrimSpace(workspaceRoot) == "" {
		return result, fmt.Errorf("skillsync: workspace root is required")
	}
	kind := opts.Kind
	if kind == "" {
		kind = "skills"
	}
	force := opts.Force
	target := filepath.Join(workspaceRoot, ".agents", kind)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return result, fmt.Errorf("skillsync: create %s: %w", target, err)
	}

	stampPath := filepath.Join(target, StampName(kind))
	previous := readStamp(stampPath)
	next := Stamp{Version: version, Files: map[string]string{}}

	// Walk the embedded tree once; every file is handled by the same three rules.
	err := fs.WalkDir(source, ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		key := path.Join(kind, rel)
		content, err := fs.ReadFile(source, rel)
		if err != nil {
			return err
		}
		digest := hash(content)
		destination := filepath.Join(target, filepath.FromSlash(rel))

		existing, readErr := os.ReadFile(destination)
		switch {
		case os.IsNotExist(readErr):
			if opts.OnlyExisting {
				return nil
			}
			if err := writeFile(destination, content); err != nil {
				return err
			}
			result.Added = append(result.Added, key)
			next.Files[key] = digest
		case readErr != nil:
			return readErr
		default:
			if hash(existing) == digest {
				next.Files[key] = digest // already current
				return nil
			}
			// Overwrite only what the last sync wrote and nobody changed since.
			if !force && previous.Files[key] != hash(existing) {
				result.Skipped = append(result.Skipped, key)
				if recorded, ok := previous.Files[key]; ok {
					next.Files[key] = recorded // still the person's file
				}
				return nil
			}
			if err := writeFile(destination, content); err != nil {
				return err
			}
			result.Updated = append(result.Updated, key)
			next.Files[key] = digest
		}
		return nil
	})
	if err != nil {
		return result, fmt.Errorf("skillsync: copy: %w", err)
	}

	// A file the engine used to ship and no longer does is removed only when it is
	// still exactly what was written here; a person's own skill is never touched.
	for key, recorded := range previous.Files {
		if _, kept := next.Files[key]; kept {
			continue
		}
		rel := strings.TrimPrefix(key, kind+"/")
		destination := filepath.Join(target, filepath.FromSlash(rel))
		existing, err := os.ReadFile(destination)
		if err != nil || hash(existing) != recorded {
			continue
		}
		if err := os.Remove(destination); err != nil {
			continue
		}
		result.Removed = append(result.Removed, key)
		removeEmptyDirs(filepath.Dir(destination), target)
	}

	sort.Strings(result.Added)
	sort.Strings(result.Updated)
	sort.Strings(result.Skipped)
	sort.Strings(result.Removed)

	if err := writeStamp(stampPath, next); err != nil {
		return result, err
	}
	result.Stamped = true
	return result, nil
}

func hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func writeFile(destination string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destination, content, 0o644)
}

func writeStamp(path string, stamp Stamp) error {
	encoded, err := json.MarshalIndent(stamp, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		return fmt.Errorf("skillsync: write stamp: %w", err)
	}
	return nil
}

func readStamp(path string) Stamp {
	stamp := Stamp{Files: map[string]string{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return stamp
	}
	if err := json.Unmarshal(raw, &stamp); err != nil || stamp.Files == nil {
		return Stamp{Files: map[string]string{}}
	}
	return stamp
}

// removeEmptyDirs walks up from a removed file, stopping at the skills root: a
// skill that lost its last file should not leave an empty directory behind that
// looks like an installed skill.
func removeEmptyDirs(dir, stop string) {
	for strings.HasPrefix(dir, stop) && dir != stop {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
