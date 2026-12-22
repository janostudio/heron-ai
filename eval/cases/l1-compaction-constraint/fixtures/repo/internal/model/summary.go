package model

// Total sums the counts of all entries.
func Total(entries []Entry) int {
	total := 0
	for _, entry := range entries {
		total += entry.Count
	}
	return total
}
