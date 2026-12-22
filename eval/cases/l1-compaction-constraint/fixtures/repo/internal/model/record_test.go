package model

import "testing"

func TestNewEntry(t *testing.T) {
	entry := NewEntry("alpha")
	if entry.Key != "alpha" || entry.Count != 1 {
		t.Fatalf("unexpected entry %+v", entry)
	}
}
