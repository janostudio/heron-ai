package server

import "example.com/fixture/internal/config"

// Server holds the runtime configuration for request handling.
type Server struct {
	cfg config.Config
}

// New builds a Server for cfg.
func New(cfg config.Config) *Server {
	return &Server{cfg: cfg}
}

// FromValues parses values and builds a Server from them.
func FromValues(values map[string]string) (*Server, error) {
	cfg, err := config.ParseConfig(values)
	if err != nil {
		return nil, err
	}
	return New(cfg), nil
}
