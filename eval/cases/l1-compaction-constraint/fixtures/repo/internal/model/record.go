package model

// Entry is a small key/value counter used by the reporting helpers.
type Entry struct {
	Key   string
	Count int
}

// NewEntry builds an Entry with a single occurrence.
func NewEntry(key string) Entry {
	return Entry{Key: key, Count: 1}
}
