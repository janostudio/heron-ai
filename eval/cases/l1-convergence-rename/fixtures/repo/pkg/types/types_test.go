package types

import "testing"

func TestEnvHost(t *testing.T) {
	env := Env{"host": "example.com"}
	if env.Host() != "example.com" {
		t.Fatalf("unexpected host %q", env.Host())
	}
}
