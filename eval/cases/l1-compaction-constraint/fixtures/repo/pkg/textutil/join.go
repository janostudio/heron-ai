package textutil

import "strings"

// Join concatenates parts with sep.
func Join(parts []string, sep string) string {
	return strings.Join(parts, sep)
}
