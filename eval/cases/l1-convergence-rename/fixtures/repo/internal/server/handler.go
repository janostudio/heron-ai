package server

// Handle returns the response body for a request path.
func (s *Server) Handle(path string) string {
	if path == "/health" {
		return "ok"
	}
	return "not found"
}
