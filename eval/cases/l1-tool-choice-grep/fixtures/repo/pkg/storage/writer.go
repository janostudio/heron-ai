package storage

// Flush writes buffered records through the legacy path.
func Flush(records []string) error {
	for _, record := range records {
		if err := legacyWrite(record); err != nil {
			return err
		}
	}
	return legacyWrite("")
}
