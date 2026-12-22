package server

// Route describes one path handled by the server.
type Route struct {
	Path string
}

// Routes lists the routes the server handles.
func (s *Server) Routes() []Route {
	return []Route{{Path: "/health"}}
}
