package logging

import "fmt"

// Line returns one formatted log line.
func (l Logger) Line(message string) string {
	return fmt.Sprintf("%s: %s", l.Prefix, message)
}
