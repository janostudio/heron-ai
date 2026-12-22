package storage

// WriteRow formats and stores a single row.
func WriteRow(row string) error {
	return legacyWrite(row)
}
