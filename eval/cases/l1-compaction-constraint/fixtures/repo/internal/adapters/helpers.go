package adapters

// copyRecords returns a shallow copy so an adapter never mutates the caller's
// slice.
func copyRecords(records []Record) []Record {
	return append([]Record(nil), records...)
}
