package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
)

// pprofMux is the profiling endpoint set. It is registered only when the
// --pprof flag asks for it, and always bound on loopback: it must never be
// reachable through the server's own listener or a wildcard bind.
func pprofMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

// startPprofServer starts the opt-in pprof endpoint on a loopback listener and
// returns the listener (for its address) and a stop function. The server is
// separate from the API listener on purpose: profiling exposes heap contents
// and goroutine stacks.
func startPprofServer(out io.Writer) (net.Listener, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, fmt.Errorf("start pprof listener: %w", err)
	}
	server := &http.Server{Handler: pprofMux()}
	go func() {
		_ = server.Serve(listener)
	}()
	_, _ = fmt.Fprintf(out, "pprof listening on http://%s/debug/pprof/\n", listener.Addr().String())
	return listener, func() { _ = server.Close() }, nil
}
