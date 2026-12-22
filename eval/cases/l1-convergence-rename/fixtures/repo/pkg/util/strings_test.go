package util

import "testing"

func TestTrim(t *testing.T) {
	if got := Trim("  Host "); got != "host" {
		t.Fatalf("unexpected %q", got)
	}
}
