package main

import (
	"bytes"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

// A wildcard bind is not an address anyone can type: what goes on the screen has
// to be this machine's own addresses, and linking-local ones are dropped because
// they look usable and are not.
func TestServeURLsOnWildcardListsEveryReachableAddress(t *testing.T) {
	local := []net.IP{
		net.ParseIP("192.168.1.23"),
		net.ParseIP("127.0.0.1"),
		net.ParseIP("169.254.10.2"),
		net.ParseIP("10.0.0.7"),
		net.ParseIP("fe80::1"),
	}
	require.Equal(t,
		[]string{"http://10.0.0.7:8080", "http://192.168.1.23:8080", "http://127.0.0.1:8080"},
		serveURLs("0.0.0.0", "8080", local))
	require.Equal(t, serveURLs("::", "8080", local), serveURLs("0.0.0.0", "8080", local))
}

// A concrete bind reports only itself: listing every local address would suggest
// the server is reachable somewhere it is not.
func TestServeURLsOnOneAddress(t *testing.T) {
	local := []net.IP{net.ParseIP("192.168.1.23")}

	require.Equal(t, []string{"http://127.0.0.1:8080"}, serveURLs("127.0.0.1", "8080", local))
	require.Equal(t, []string{"http://192.168.1.23:8080"}, serveURLs("192.168.1.23", "8080", local))
	require.Equal(t, []string{"http://[::1]:8080"}, serveURLs("::1", "8080", local))
	require.Equal(t, []string{"http://localhost:8080"}, serveURLs("localhost", "8080", local))
}

// The token is what makes a non-loopback bind usable at all, so it has to be on
// the same screen as the address.
func TestPrintServeEndpointShowsTheToken(t *testing.T) {
	var out bytes.Buffer
	printServeEndpoint(&out, "0.0.0.0", "8080", "s3cret", true, []net.IP{net.ParseIP("192.168.1.23")})

	printed := out.String()
	require.Contains(t, printed, "listening on 0.0.0.0:8080")
	require.Contains(t, printed, "http://192.168.1.23:8080")
	require.Contains(t, printed, "token s3cret")
}

// A loopback run has no token by default, and saying so is better than leaving
// the reader to wonder whether one was meant to be there.
func TestPrintServeEndpointSaysWhenNoTokenIsNeeded(t *testing.T) {
	var out bytes.Buffer
	printServeEndpoint(&out, "127.0.0.1", "8080", "", true, nil)

	printed := out.String()
	require.Contains(t, printed, "http://127.0.0.1:8080")
	require.Contains(t, printed, "token (none — loopback only)")
}

// A redirected run is the one a log collector sees: the address is what it needs,
// the credential is not.
func TestPrintServeEndpointHidesAnEnvironmentTokenFromAPipe(t *testing.T) {
	var out bytes.Buffer
	printServeEndpoint(&out, "0.0.0.0", "8080", "s3cret", false, []net.IP{net.ParseIP("192.168.1.23")})

	printed := out.String()
	require.Contains(t, printed, "http://192.168.1.23:8080")
	require.NotContains(t, printed, "s3cret")
	require.Contains(t, printed, "HERON_SERVE_TOKEN")
}
