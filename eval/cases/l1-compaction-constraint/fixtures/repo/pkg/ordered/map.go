package ordered

// Map is a small insertion-ordered map.
type Map struct {
	keys   []string
	values map[string]string
}

// Set stores key under value, keeping first-insert order.
func (m *Map) Set(key, value string) {
	if m.values == nil {
		m.values = map[string]string{}
	}
	if _, exists := m.values[key]; !exists {
		m.keys = append(m.keys, key)
	}
	m.values[key] = value
}

// Get returns the stored value and whether it exists.
func (m *Map) Get(key string) (string, bool) {
	value, ok := m.values[key]
	return value, ok
}

// Keys returns the keys in insertion order.
func (m *Map) Keys() []string {
	return append([]string(nil), m.keys...)
}
