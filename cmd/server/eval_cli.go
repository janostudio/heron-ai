package main

import (
	"fmt"
	"io"
	"os"

	"github.com/heron-ai/heron-engine/internal/evalrun"
)

func runEvalCLI(args []string) {
	if err := runEval(args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// runEval implements `heron eval` entirely in this binary: the runner, case
// loader, checks and result aggregation are compiled in, and the engine under
// test is this same executable. No environment variables or external scripts
// are involved.
func runEval(args []string, stdout, stderr io.Writer) error {
	return evalrun.RunCLI(args, stdout, stderr, evalrun.BuildInfo{Version: version, Commit: commit})
}
