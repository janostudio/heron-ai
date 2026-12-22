package model

// Keep returns the entries whose count is at least min.
func Keep(entries []Entry, min int) []Entry {
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if entry.Count >= min {
			out = append(out, entry)
		}
	}
	return out
}
