package textutil

import "strconv"

// Quote returns value quoted as a Go string literal.
func Quote(value string) string {
	return strconv.Quote(value)
}
