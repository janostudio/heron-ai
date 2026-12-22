package cli

import "strings"

// Flags parses --key=value arguments into a map.
func Flags(args []string) map[string]string {
	out := map[string]string{}
	for _, arg := range args {
		arg = strings.TrimPrefix(arg, "--")
		if key, value, ok := strings.Cut(arg, "="); ok {
			out[key] = value
		}
	}
	return out
}
