package util

import "fmt"

// Logf writes one formatted line to stdout.
func Logf(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
}
