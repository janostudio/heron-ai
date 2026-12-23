package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/internal/evalrun"
)

func TestEvalNoArgsPrintsUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	err := runEval(nil, &out, &errOut)
	if !errors.Is(err, evalrun.ErrUnknownSubcommand) {
		t.Fatalf("expected unknown subcommand error, got %v", err)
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
	if !errors.Is(err, evalrun.ErrUnknownSubcommand) {
		t.Fatalf("expected unknown subcommand error, got %v", err)
	}
}

func TestEvalCheckRepositoryCases(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := runEval([]string{"check", "../../eval/cases"}, &out, &errOut); err != nil {
		t.Fatalf("check: %v", err)
	}
	if !strings.Contains(out.String(), "ok:") || !strings.Contains(out.String(), "scaffold=") {
		t.Fatalf("unexpected check output: %q", out.String())
	}
}

func TestEvalCheckMissingCasesDir(t *testing.T) {
	var out, errOut bytes.Buffer
	err := runEval([]string{"check", "no-such-dir"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "cases directory not found") {
		t.Fatalf("expected missing cases error, got %v", err)
	}
}
