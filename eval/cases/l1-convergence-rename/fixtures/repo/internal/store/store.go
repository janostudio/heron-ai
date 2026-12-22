package store

import "example.com/fixture/internal/config"

// Store holds the configuration used for persistence lookups.
type Store struct {
	cfg config.Config
}

// New builds a Store for cfg.
func New(cfg config.Config) *Store {
	return &Store{cfg: cfg}
}

// Host returns the configured host name.
func (s *Store) Host() string {
	return s.cfg.Host
}
