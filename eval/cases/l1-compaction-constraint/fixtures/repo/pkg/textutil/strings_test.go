package textutil

import "testing"

func TestFirstLine(t *testing.T) {
	if got := FirstLine("one\ntwo"); got != "one" {
		t.Fatalf("got %q", got)
	}
	if got := FirstLine("only"); got != "only" {
		t.Fatalf("got %q", got)
	}
}
