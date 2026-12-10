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
)

//go:embed agents teams skills
var definitions embed.FS

// Definitions is the read-only tree of built-in definition files. Layout
// mirrors the workspace: agents/<name>/AGENT.md, teams/<name>.yml and
// skills/<name>/**.
func Definitions() embed.FS { return definitions }

// Skills is the skills subtree of the embedded definitions.
//
// Agents and teams are loaded from here directly, but skills are read from the
// workspace: they are edited there, and an engine that overwrote them on every
// start would make editing pointless. They ship here anyway, because the copy in
// a project tree drifts — it stops matching the engine it runs on, and a skill
// that documents behaviour the binary no longer has is worse than no skill.
// internal/skillsync decides when the workspace copy may be replaced.
func Skills() (fs.FS, error) { return fs.Sub(definitions, "skills") }
