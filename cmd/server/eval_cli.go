package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

var errUnknownEvalSubcommand = errors.New("unknown eval subcommand")

// evalRunner executes the Python runner. It is a variable so tests can inspect
// the forwarded command without starting a process.
var evalRunner = func(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Stdin = os.Stdin
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 1, err
}

const evalUsageText = `usage: heron eval <command> [args]

commands:
  check   <cases-dir>    validate cases without running a model
  run     <cases-dir>    run cases (--model <id>, --arm heron|heron-lite, --epochs N, --timeout S, --output DIR)
  results <run-dir>      aggregate result.json under a run dir (--json)
  view    <run-dir>      print the result table for a run dir
`

func evalUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, evalUsageText)
}

func runEvalCLI(args []string) {
	if err := runEval(args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func runEval(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		evalUsage(stderr)
		return errUnknownEvalSubcommand
	}
	switch args[0] {
	case "check", "run", "results", "view":
	case "-h", "--help", "help":
		evalUsage(stdout)
		return nil
	default:
		evalUsage(stderr)
		return fmt.Errorf("%w: %s", errUnknownEvalSubcommand, args[0])
	}

	script, err := evalScriptPath()
	if err != nil {
		return err
	}
	python := os.Getenv("HERON_EVAL_PYTHON")
	if python == "" {
		python = "python3"
	}
	code, err := evalRunner(evalCommand(python, script, args), stdout, stderr)
	if err != nil {
		return fmt.Errorf("run eval: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("heron eval %s exited with code %d", args[0], code)
	}
	return nil
}

func evalScriptPath() (string, error) {
	dir := os.Getenv("HERON_EVAL_DIR")
	if dir == "" {
		dir = "eval"
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	script := filepath.Join(abs, "heron_cli.py")
	if _, err := os.Stat(script); err != nil {
		return "", fmt.Errorf(
			"eval runner not found at %s (run from the repository root or set HERON_EVAL_DIR)",
			script,
		)
	}
	return script, nil
}

func evalCommand(python, script string, args []string) *exec.Cmd {
	cmd := exec.Command(python, append([]string{script}, args...)...)
	env := os.Environ()
	if exe, err := os.Executable(); err == nil {
		env = append(env, "HERON_EVAL_BIN="+exe)
	}
	cmd.Env = env
	return cmd
}
