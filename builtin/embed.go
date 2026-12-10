// Package builtin holds the definitions the engine ships with itself.
//
// They are compiled into the binary rather than installed beside it because a
// definition that arrives with a release has to behave the same way everywhere:
// the alternative is a copy in every project tree, which drifts per project and
// silently stops matching the engine it runs on.
package builtin

import "embed"

//go:embed agents teams
var definitions embed.FS

// Definitions is the read-only tree of built-in definition files. Layout
// mirrors the workspace: agents/<name>/AGENT.md and teams/<name>.yml.
func Definitions() embed.FS { return definitions }
