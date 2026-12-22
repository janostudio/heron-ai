package textutil

import "strings"

// FirstLine returns the first line of value.
func FirstLine(value string) string {
	if index := strings.IndexByte(value, '\n'); index >= 0 {
		return value[:index]
	}
	return value
}
