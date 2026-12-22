package ordered

import "testing"

func TestMapKeepsInsertionOrder(t *testing.T) {
	var m Map
	m.Set("b", "2")
	m.Set("a", "1")
	m.Set("b", "3")
	if keys := m.Keys(); len(keys) != 2 || keys[0] != "b" || keys[1] != "a" {
		t.Fatalf("unexpected keys %v", keys)
	}
	if value, ok := m.Get("b"); !ok || value != "3" {
		t.Fatalf("unexpected value %q %v", value, ok)
	}
}
