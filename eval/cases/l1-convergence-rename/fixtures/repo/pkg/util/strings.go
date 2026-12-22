package util

import "strings"

// Trim lowercases and trims a value.
func Trim(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
