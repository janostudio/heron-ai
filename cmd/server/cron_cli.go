package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const cronUsageText = `Usage:
  heron cron ls [--json] [--flow <path>]
  heron cron add --id <id> --expr "<cron expr>" --prompt "<text>" [--team <team>] [--tz <IANA>] [--disabled] [--flow <path>]
  heron cron rm <id> [--flow <path>]

Cron definitions live in .agents/crons/<id>.yml. add and rm go through the same
writer as the Define tool: the tree is re-validated and rolled back on failure.
ls reads the loaded definitions plus .agents/data/cron/state.json.
`

func runCronCLI(args []string) {
	os.Exit(runCron(args, os.Stdout, os.Stderr))
}

func runCron(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, cronUsageText)
		return 2
	}
	switch args[0] {
	case "ls":
		return runCronLs(args[1:], stdout, stderr)
	case "add":
		return runCronAdd(args[1:], stdout, stderr)
	case "rm":
		return runCronRm(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		_, _ = io.WriteString(stdout, cronUsageText)
		return 0
	default:
		_, _ = io.WriteString(stderr, cronUsageText)
		_, _ = fmt.Fprintf(stderr, "Unknown cron subcommand %q\n", args[0])
		return 2
	}
}

// cronRow mirrors view.cronRow's field names and JSON tags so `heron cron ls
// --json` reads the same as GET /api/crons. The server's leader field is
// omitted on purpose: leader state only means something inside the serving
// process.
type cronRow struct {
	ID               string `json:"id"`
	Expr             string `json:"expr"`
	TZ               string `json:"tz"`
	Team             string `json:"team"`
	Prompt           string `json:"prompt"`
	Enabled          bool   `json:"enabled"`
	SessionID        string `json:"session_id"`
	NextFireAt       string `json:"next_fire_at"`
	LastScheduledFor string `json:"last_scheduled_for"`
	LastFiredAt      string `json:"last_fired_at"`
	LastStatus       string `json:"last_status"`
	LastError        string `json:"last_error"`
}

type cronStateEntry struct {
	SessionID        string `json:"session_id"`
	LastScheduledFor string `json:"last_scheduled_for"`
	LastFiredAt      string `json:"last_fired_at"`
	LastStatus       string `json:"last_status"`
	LastError        string `json:"last_error"`
	NextFireAt       string `json:"next_fire_at"`
}

type cronStateFile struct {
	Crons map[string]*cronStateEntry `json:"crons"`
}

const cronStateCLIPath = ".agents/data/cron/state.json"

func runCronLs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cron ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, cronUsageText) }
	asJSON := fs.Bool("json", false, "Print rows as a JSON array")
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "Error: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	defs, code := loadCronDefinitions(strings.TrimSpace(*flow), "`heron cron ls`", stderr)
	if code != 0 {
		return code
	}
	rows := buildCronCLIRows(defs, readCronStateFile())
	if *asJSON {
		data, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, string(data))
		return 0
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(stdout, "no crons")
		return 0
	}
	for _, row := range rows {
		status := "enabled"
		if !row.Enabled {
			status = "disabled"
		}
		line := fmt.Sprintf("%s\texpr=%s\tteam=%s\t%s", row.ID, row.Expr, row.Team, status)
		if row.TZ != "" {
			line += "\ttz=" + row.TZ
		}
		if row.NextFireAt != "" {
			line += "\tnext=" + row.NextFireAt
		}
		if row.LastStatus != "" {
			line += "\tlast=" + row.LastStatus
		}
		_, _ = fmt.Fprintln(stdout, line)
	}
	return 0
}

func runCronAdd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cron add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, cronUsageText) }
	id := fs.String("id", "", "Cron id (letters, digits, - or _); becomes .agents/crons/<id>.yml")
	expr := fs.String("expr", "", "Cron expression (six fields: sec min hour day month dow)")
	prompt := fs.String("prompt", "", "Prompt text for each fired turn")
	team := fs.String("team", "", "Optional flow binding to run the turn on (default: entry team)")
	tz := fs.String("tz", "", "Optional IANA time zone, e.g. Asia/Shanghai")
	disabled := fs.Bool("disabled", false, "Create the cron disabled")
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "Error: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	cronID := strings.TrimSpace(*id)
	if cronID == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --id is required")
		return 1
	}
	cronExpr := strings.TrimSpace(*expr)
	if cronExpr == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --expr is required")
		return 1
	}
	cronPrompt := strings.TrimSpace(*prompt)
	if cronPrompt == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --prompt is required")
		return 1
	}

	writer, _, code := newCronWriter(strings.TrimSpace(*flow), "`heron cron add`", stderr)
	if code != 0 {
		return code
	}
	spec := types.CronSpec{
		ID:       cronID,
		Expr:     cronExpr,
		Timezone: strings.TrimSpace(*tz),
		Prompt:   cronPrompt,
		Team:     strings.TrimSpace(*team),
	}
	if *disabled {
		off := false
		spec.Enabled = &off
	}
	created, err := writer.CreateCron(context.Background(), spec)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "created cron %s (expr=%s)\n", created.ID, created.Expr)
	return 0
}

func runCronRm(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cron rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, cronUsageText) }
	idFlag := fs.String("id", "", "Cron id to delete")
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cronID := strings.TrimSpace(*idFlag)
	if fs.NArg() > 0 {
		if cronID != "" {
			_, _ = fmt.Fprintf(stderr, "Error: unexpected argument %q (id already given via --id)\n", fs.Arg(0))
			return 2
		}
		cronID = strings.TrimSpace(fs.Arg(0))
	}
	if cronID == "" {
		_, _ = io.WriteString(stderr, cronUsageText)
		return 2
	}

	writer, _, code := newCronWriter(strings.TrimSpace(*flow), "`heron cron rm`", stderr)
	if code != 0 {
		return code
	}
	result, err := writer.Delete(context.Background(), definitions.DeleteRequest{
		Kind: definitions.DeleteKindCron,
		Name: cronID,
	})
	if err != nil {
		if errors.Is(err, definitions.ErrCronNotFound) {
			_, _ = fmt.Fprintf(stderr, "Error: cron %q does not exist\n", cronID)
			return 1
		}
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	deleted := strings.Join(result.Deleted, ", ")
	if deleted == "" {
		deleted = "crons/" + cronID + ".yml"
	}
	_, _ = fmt.Fprintf(stdout, "deleted cron %s (%s)\n", cronID, deleted)
	return 0
}

// newCronWriter loads the workspace definitions and builds the same writer the
// Define tool and the HTTP handler use, so add/rm get staging validation and
// rollback for free.
func newCronWriter(flowArg, mode string, stderr io.Writer) (*definitions.Writer, *types.Definitions, int) {
	resolvedFlow := resolveFlowPath(flowArg)
	if resolvedFlow == "" {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", flowMissingError(mode))
		return nil, nil, 1
	}
	absFlow, err := filepath.Abs(resolvedFlow)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: resolve flow path %q: %v\n", resolvedFlow, err)
		return nil, nil, 1
	}
	defs, err := config.NewConfigLoader(".").LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: resolvedFlow,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: config invalid: %v\n", err)
		return nil, nil, 1
	}
	store := types.NewDefinitionStore(defs, config.ConfigRootForFlow(absFlow), absFlow)
	return definitions.NewWriter(store), defs, 0
}

func loadCronDefinitions(flowArg, mode string, stderr io.Writer) (*types.Definitions, int) {
	resolvedFlow := resolveFlowPath(flowArg)
	if resolvedFlow == "" {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", flowMissingError(mode))
		return nil, 1
	}
	defs, err := config.NewConfigLoader(".").LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: resolvedFlow,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: config invalid: %v\n", err)
		return nil, 1
	}
	return defs, 0
}

func readCronStateFile() cronStateFile {
	state := cronStateFile{}
	data, err := os.ReadFile(filepath.FromSlash(cronStateCLIPath))
	if err != nil {
		return state
	}
	_ = json.Unmarshal(data, &state)
	return state
}

// buildCronCLIRows mirrors view.buildCronRows: the definition fields plus the
// last runtime state from state.json, ordered by next fire time then id.
func buildCronCLIRows(defs *types.Definitions, state cronStateFile) []cronRow {
	rows := make([]cronRow, 0)
	if defs == nil {
		return rows
	}
	for _, spec := range defs.Crons {
		team := strings.TrimSpace(spec.Team)
		if team == "" {
			team = defs.Flow.EntryTeamID
		}
		row := cronRow{
			ID:      spec.ID,
			Expr:    spec.Expr,
			TZ:      spec.Timezone,
			Team:    team,
			Prompt:  spec.Prompt,
			Enabled: spec.IsEnabled(),
		}
		if st := state.Crons[spec.ID]; st != nil {
			row.SessionID = st.SessionID
			row.NextFireAt = st.NextFireAt
			row.LastScheduledFor = st.LastScheduledFor
			row.LastFiredAt = st.LastFiredAt
			row.LastStatus = st.LastStatus
			row.LastError = st.LastError
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, aErr := time.Parse(time.RFC3339, rows[i].NextFireAt)
		b, bErr := time.Parse(time.RFC3339, rows[j].NextFireAt)
		switch {
		case aErr == nil && bErr == nil && !a.Equal(b):
			return a.Before(b)
		case aErr == nil && bErr != nil:
			return true
		case aErr != nil && bErr == nil:
			return false
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}
