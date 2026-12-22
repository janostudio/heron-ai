package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalNoArgsPrintsUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	err := runEval(nil, &out, &errOut)
	if !errors.Is(err, errUnknownEvalSubcommand) {
		t.Fatalf("expected errUnknownEvalSubcommand, got %v", err)
	}
	if !strings.Contains(errOut.String(), "usage: heron eval") {
		t.Fatalf("expected usage, got %q", errOut.String())
	}
}

func TestEvalHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := runEval([]string{"--help"}, &out, &errOut); err != nil {
		t.Fatalf("help: %v", err)
	}
	if !strings.Contains(out.String(), "usage: heron eval") {
		t.Fatalf("expected usage, got %q", out.String())
	}
}

func TestEvalUnknownSubcommand(t *testing.T) {
	var out, errOut bytes.Buffer
	err := runEval([]string{"bogus"}, &out, &errOut)
	if !errors.Is(err, errUnknownEvalSubcommand) {
		t.Fatalf("expected errUnknownEvalSubcommand, got %v", err)
	}
	if !strings.Contains(errOut.String(), "usage: heron eval") {
		t.Fatalf("expected usage, got %q", errOut.String())
	}
}

func TestEvalMissingRunner(t *testing.T) {
	t.Setenv("HERON_EVAL_DIR", t.TempDir())
	var out, errOut bytes.Buffer
	err := runEval([]string{"check", "cases"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "eval runner not found") {
		t.Fatalf("expected missing runner error, got %v", err)
	}
}

func TestEvalForwardsArgsAndEnv(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "heron_cli.py")
	if err := os.WriteFile(script, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERON_EVAL_DIR", dir)
	t.Setenv("HERON_EVAL_PYTHON", "fake-python")

	prev := evalRunner
	defer func() { evalRunner = prev }()
	var got *exec.Cmd
	evalRunner = func(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
		got = cmd
		return 0, nil
	}

	var out, errOut bytes.Buffer
	if err := runEval([]string{"check", "cases"}, &out, &errOut); err != nil {
		t.Fatalf("runEval: %v", err)
	}
	want := []string{"fake-python", script, "check", "cases"}
	if strings.Join(got.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v, want %v", got.Args, want)
	}
	found := false
	for _, entry := range got.Env {
		if strings.HasPrefix(entry, "HERON_EVAL_BIN=") {
			found = true
		}
	}
	if !found {
		t.Fatal("HERON_EVAL_BIN not set on forwarded command")
	}
}

func TestEvalNonzeroExitIsError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "heron_cli.py"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERON_EVAL_DIR", dir)
	prev := evalRunner
	defer func() { evalRunner = prev }()
	evalRunner = func(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
		return 2, nil
	}

	var out, errOut bytes.Buffer
	err := runEval([]string{"check", "cases"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "exited with code 2") {
		t.Fatalf("expected exit code error, got %v", err)
	}
}
