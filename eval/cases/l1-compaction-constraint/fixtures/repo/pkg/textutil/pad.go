package textutil

import "strings"

// PadRight pads value with spaces up to width.
func PadRight(value string, width int) string {
	if len(value) >= width {
		return value
	}
	return value + strings.Repeat(" ", width-len(value))
}
