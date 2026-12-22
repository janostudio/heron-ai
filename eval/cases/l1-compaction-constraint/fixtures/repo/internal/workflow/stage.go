package workflow

import "strings"

// Stage transforms the carried value in a pipeline.
type Stage struct {
	Name string
	Run  func(string) string
}

// Upper uppercases the carried value.
func Upper() Stage {
	return Stage{Name: "upper", Run: strings.ToUpper}
}

// Lower lowercases the carried value.
func Lower() Stage {
	return Stage{Name: "lower", Run: strings.ToLower}
}
