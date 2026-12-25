package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The pprof endpoint is opt-in and lives on its own loopback listener; a plain
// API mux must not carry /debug/pprof.
func TestPprofServerIsLoopbackOnlyAndOptIn(t *testing.T) {
	// An API mux built without the opt-in does not answer pprof paths.
	plain := http.NewServeMux()
	rec := httptest.NewRecorder()
	plain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("an opt-out mux must not serve /debug/pprof, status = %d", rec.Code)
	}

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
}
