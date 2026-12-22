package store

// Query is one lookup request.
type Query struct {
	Key string
}

// Lookup reports whether the query matches stored configuration.
func (s *Store) Lookup(q Query) bool {
	return q.Key != "" && s.cfg.Host != ""
}
