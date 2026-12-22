package workflow

import "testing"

func TestPipelineExecute(t *testing.T) {
	pipeline := Pipeline{Stages: []Stage{Trim(), Upper(), Prefix(">")}}
	if got := pipeline.Execute("  hello "); got != ">HELLO" {
		t.Fatalf("got %q", got)
	}
}
