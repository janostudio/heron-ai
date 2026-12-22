package main

import "testing"

func TestRun(t *testing.T) {
	if got := run("tool"); got != "tool" {
		t.Fatalf("got %q", got)
	}
}
