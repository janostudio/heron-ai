package main

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The pprof endpoint is opt-in and lives on its own loopback listener; that
// listener carries only the profiling paths, never the API routes.
func TestPprofServerIsLoopbackOnlyAndOptIn(t *testing.T) {
	var out bytes.Buffer
	listener, stop, err := startPprofServer(&out)
	if err != nil {
		t.Fatalf("start pprof: %v", err)
	}
	defer stop()
	if host := listener.Addr().String(); !strings.HasPrefix(host, "127.0.0.1:") {
		t.Fatalf("pprof listener must bind loopback, got %s", host)
	}
	response, err := http.Get("http://" + listener.Addr().String() + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET pprof index: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("pprof index status = %d, want 200", response.StatusCode)
	}
	if !strings.Contains(out.String(), "pprof listening on") {
		t.Fatalf("expected the pprof address on stdout, got %q", out.String())
	}
	// The profiling listener is separate so profile access never widens the
	// API surface: an API path must not resolve there.
	apiResponse, err := http.Get("http://" + listener.Addr().String() + "/api/sessions")
	if err != nil {
		t.Fatalf("GET API path on the pprof listener: %v", err)
	}
	defer apiResponse.Body.Close()
	_, _ = io.ReadAll(apiResponse.Body)
	if apiResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("the pprof listener must not serve API routes, status = %d", apiResponse.StatusCode)
	}
}
