package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const configUsageText = `Usage: heron config show [--section flow|teams|agents|models|all] [--name <name>] [--flow <path>]

Prints the effective configuration snapshot for this workspace as JSON, in the
same shape the built-in Config tool returns. It is loaded from the definition
tree now (no runtime needed), so settings.json overrides and engine-added
bindings are already applied.
`

// runConfigCLI is `heron config show`: ask the Config tool for the snapshot
// and print its content, without starting a runtime or resolving a provider.
func runConfigCLI(args []string) {
	os.Exit(runConfig(args, os.Stdout, os.Stderr))
}

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, configUsageText)
		return 2
	}
	switch args[0] {
	case "show":
		return runConfigShow(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		_, _ = io.WriteString(stdout, configUsageText)
		return 0
	default:
		_, _ = io.WriteString(stderr, configUsageText)
		_, _ = fmt.Fprintf(stderr, "Unknown config subcommand %q\n", args[0])
		return 2
	}
}

func runConfigShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, configUsageText) }
	section := fs.String("section", "flow", "Section to return: flow | teams | agents | models | all")
	name := fs.String("name", "", "Optional binding or Agent name (for teams/agents)")
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "Error: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	want := strings.TrimSpace(*section)
	switch want {
	case "flow", "teams", "agents", "models", "all":
	default:
		_, _ = fmt.Fprintf(stderr, "Error: unknown section %q; use flow, teams, agents, models or all\n", want)
		return 1
	}

	resolvedFlow := resolveFlowPath(strings.TrimSpace(*flow))
	if resolvedFlow == "" {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", flowMissingError("`heron config show`"))
		return 1
	}
	absFlow, err := filepath.Abs(resolvedFlow)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: resolve flow path %q: %v\n", resolvedFlow, err)
		return 1
	}
	defs, err := config.NewConfigLoader(".").LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: resolvedFlow,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: config invalid: %v\n", err)
		return 1
	}
	store := types.NewDefinitionStore(defs, config.ConfigRootForFlow(absFlow), absFlow)
	result, err := agent.NewConfigTool(store).Execute(context.Background(), map[string]any{
		"section": want,
		"name":    strings.TrimSpace(*name),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if !result.Success {
		_, _ = fmt.Fprintf(stderr, "Error: %s\n", result.Error)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, result.Content)
	return 0
}
