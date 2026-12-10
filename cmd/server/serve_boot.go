package main

import (
	"os"

	"github.com/heron-ai/heron-engine/internal/app"
	"github.com/heron-ai/heron-engine/internal/logging"
)

// installBootstrapLogger puts a working file logger in place before the runtime is
// built.
//
// Everything the runtime loads — the flow, the teams, the agent frontmatter — can
// fail before internal/app has had a chance to install its logger, and until now
// that failure produced one line on stderr and nothing in .agents/data/logs. A
// serve that never came up then looked identical to one that was never started.
func installBootstrapLogger(levelOverride string) *logging.RotatingLogger {
	logger := app.NewExecutionLogger(".", levelOverride)
	logging.SetDefault(logger)
	return logger
}

// serveFailureFields is the payload of the startup failure line, kept separate
// from the exit so it can be asserted.
func serveFailureFields(reason string, extra map[string]any, err error) map[string]any {
	fields := map[string]any{"reason": reason}
	for key, value := range extra {
		fields[key] = value
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	return fields
}

// failServe reports a startup failure where an operator will look for it, flushes
// the log, and exits.
func failServe(logger *logging.RotatingLogger, reason string, extra map[string]any, err error) {
	logging.Error("serve: failed to start", serveFailureFields(reason, extra, err))
	if logger != nil {
		_ = logger.Close()
	}
	if err != nil {
		// stderr is not redundant: the log file may be the thing that could not be
		// written, and the person running the command is looking at the terminal.
		_, _ = os.Stderr.WriteString("Error: " + err.Error() + "\n")
	}
	os.Exit(1)
}
