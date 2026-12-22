package workflow

import "strings"

// Trim trims surrounding whitespace.
func Trim() Stage {
	return Stage{Name: "trim", Run: strings.TrimSpace}
}

// Prefix prepends a fixed string.
func Prefix(prefix string) Stage {
	return Stage{Name: "prefix", Run: func(value string) string { return prefix + value }}
}
