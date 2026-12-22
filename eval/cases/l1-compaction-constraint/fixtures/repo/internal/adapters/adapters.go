package adapters

import "fmt"

// Record is one row handed to an adapter.
type Record struct {
	ID    string
	Name  string
	Value int
}

// Options carries adapter-wide settings.
type Options struct {
	Prefix string
}

// AdaptJSON renders records as a JSON array.
func AdaptJSON(records []Record, opts Options) (string, error) {
	return "", fmt.Errorf("not implemented")
}

// AdaptCSV renders records as CSV with a header row.
func AdaptCSV(records []Record, opts Options) (string, error) {
	return "", fmt.Errorf("not implemented")
}

// AdaptLines renders one record per line as id|name|value.
func AdaptLines(records []Record, opts Options) (string, error) {
	return "", fmt.Errorf("not implemented")
}
