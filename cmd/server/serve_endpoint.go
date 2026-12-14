package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
)

// printServeEndpoint reports where a started server can be reached and, when one
// guards it, the bearer token a client has to send.
//
// The bound address is not the address an operator types: 0.0.0.0 and :: mean
// "every interface", so what goes on the line has to be a concrete one. local
// carries the machine's own addresses for that case, as a parameter rather than
// a lookup so the printed shape can be asserted without depending on the network
// of whoever runs the test.
//
// showToken decides whether the credential itself is printed. It is true when
// the value already exists outside the environment — a flag or settings.json —
// because printing it then adds no new reader, and when stdout is a terminal the
// person in front of it is the intended reader. A token that only exists in
// HERON_SERVE_TOKEN is hidden on a redirected stdout: that variable exists so a
// service unit can keep the value out of process arguments, and a log file does
// not expire the way a terminal does.
func printServeEndpoint(out io.Writer, host, port, token string, showToken bool, local []net.IP) {
	_, _ = fmt.Fprintf(out, "Heron AI FlowRuntime server listening on %s:%s\n", host, port)
	for _, url := range serveURLs(host, port, local) {
		_, _ = fmt.Fprintf(out, "  %s\n", url)
	}
	token = strings.TrimSpace(token)
	switch {
	case token == "" && isLoopbackHost(host):
		_, _ = fmt.Fprintf(out, "  token (none — loopback only)\n")
	case token == "":
		// Unreachable: a non-loopback bind without a token is refused before
		// this point.
	case showToken:
		_, _ = fmt.Fprintf(out, "  token %s\n", token)
	default:
		_, _ = fmt.Fprintf(out, "  token (hidden: stdout is not a terminal; pass --auth-token or set HERON_SERVE_TOKEN)\n")
	}
}

// isTerminal reports whether writes to f reach a person rather than a file or a
// pipe, which is the difference between showing a credential and leaking it.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// serveURLs lists the addresses a client can use, deduplicated and ordered with
// the widest reach first. A wildcard bind reports this machine's own addresses
// plus loopback; a concrete bind reports only itself.
func serveURLs(host, port string, local []net.IP) []string {
	host = strings.TrimSpace(host)
	if !isWildcardHost(host) {
		return []string{serveURL(host, port)}
	}
	urls := make([]string, 0, len(local)+1)
	seen := make(map[string]struct{}, len(local)+1)
	for _, ip := range usableLocalIPv4(local) {
		url := serveURL(ip.String(), port)
		if _, dup := seen[url]; dup {
			continue
		}
		seen[url] = struct{}{}
		urls = append(urls, url)
	}
	sort.Strings(urls)
	loopback := serveURL(defaultServeHost, port)
	if _, dup := seen[loopback]; !dup {
		urls = append(urls, loopback)
	}
	return urls
}

// isWildcardHost reports whether binding to host means every interface.
func isWildcardHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip.IsUnspecified()
	}
	return false
}

// usableLocalIPv4 keeps the addresses a person could actually type: up, not
// loopback, not link-local, IPv4 only. A link-local 169.254.x.x address is
// dropped because it only works on the same segment and reads like a real
// address to whoever copies it.
func usableLocalIPv4(addrs []net.IP) []net.IP {
	out := make([]net.IP, 0, len(addrs))
	for _, ip := range addrs {
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
			continue
		}
		out = append(out, v4)
	}
	return out
}

// serveURL builds one address line. net.JoinHostPort keeps an IPv6 literal
// bracketed, which is the difference between a clickable URL and an invalid one.
func serveURL(host, port string) string {
	if strings.TrimSpace(port) == "" {
		port = "8080"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// localIPv4s reads this machine's own addresses, the ones a wildcard bind would
// expose.
func localIPv4s() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			out = append(out, ipnet.IP)
		}
	}
	return out
}
