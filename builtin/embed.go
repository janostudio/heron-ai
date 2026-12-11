// Package builtin holds the definitions the engine ships with itself.
//
// They are compiled into the binary rather than installed beside it because a
// definition that arrives with a release has to behave the same way everywhere:
// the alternative is a copy in every project tree, which drifts per project and
// silently stops matching the engine it runs on.
package builtin

import (
	"embed"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed agents teams skills
var definitions embed.FS

// SkillScheme is the prefix that names a file inside the embedded skill tree.
//
// It is not a workspace path and never reaches the filesystem: the tool layer
// resolves it against this package before the workspace is consulted. A skill
// whose text ships with the binary has nothing in the workspace to delete,
// edit, or leave behind at an older version, which is why there is no copy on
// disk and no sync step.
const SkillScheme = "heron://skills/"

// Definitions is the read-only tree of built-in definition files. Layout
// mirrors the workspace: agents/<name>/AGENT.md, teams/<name>.yml and
// skills/<name>/**.
func Definitions() embed.FS { return definitions }

// Skills is the skills subtree of the embedded definitions.
func Skills() (fs.FS, error) { return fs.Sub(definitions, "skills") }

// SkillPath builds the virtual path a Skill's SKILL.md is named by.
func SkillPath(name string) string { return SkillScheme + name + "/SKILL.md" }

// ResolveSkillPath reports the skills-tree-relative path a virtual path names.
//
// The result is always inside the embedded tree: a virtual path naming ".."
// is rejected rather than cleaned, because accepting it would let a caller
// reach files outside skills/ through a scheme that only documents that tree.
func ResolveSkillPath(virtual string) (string, bool) {
	virtual = strings.TrimSpace(virtual)
	if !strings.HasPrefix(virtual, SkillScheme) {
		return "", false
	}
	rel := strings.TrimPrefix(virtual, SkillScheme)
	if rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") {
		return "", false
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

// SkillFile reads a file from the embedded skill tree by its relative path
// (for example "heron-meta/references/tune.md").
func SkillFile(rel string) ([]byte, bool) {
	skills, err := Skills()
	if err != nil {
		return nil, false
	}
	data, err := fs.ReadFile(skills, rel)
	if err != nil {
		return nil, false
	}
	return data, true
}

// SkillNames lists the built-in skills, sorted. A directory counts as a skill
// when it holds a SKILL.md, which is the same test the workspace loader uses.
func SkillNames() []string {
	skills, err := Skills()
	if err != nil {
		return nil
	}
	entries, err := fs.ReadDir(skills, ".")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := fs.Stat(skills, path.Join(entry.Name(), "SKILL.md")); err != nil {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

// SkillFileExists reports whether a path exists inside one built-in skill, so a
// skill's declared scripts can be checked without a copy on disk.
func SkillFileExists(skill, rel string) bool {
	skills, err := Skills()
	if err != nil {
		return false
	}
	clean := path.Clean(path.Join(skill, rel))
	if clean == "." || strings.HasPrefix(clean, "../") {
		return false
	}
	info, err := fs.Stat(skills, clean)
	return err == nil && !info.IsDir()
}
