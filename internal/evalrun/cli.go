package evalrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ErrUnknownSubcommand is returned for a missing or unknown `heron eval`
// subcommand so callers can distinguish a usage error from a failed run.
var ErrUnknownSubcommand = errors.New("unknown eval subcommand")

// UsageText is printed by `heron eval --help` and on usage errors.
const UsageText = `usage: heron eval <command> [args]

commands:
  check   <cases-dir>    validate cases without running a model
  run     <cases-dir>    run cases (--model <id>, --arm repl-on|repl-off|keep, --epochs N, --timeout S, --output DIR, --workspace DIR)
  results <run-dir>      aggregate result.json under a run dir (--json, --detail)
  view    <run-dir>      print the result table for a run dir
`

// BuildInfo carries the version the running binary reports.
type BuildInfo struct {
	Version string
	Commit  string
}

// versionLine prefers the commit stamped at build time and falls back to the
// checkout's HEAD when the binary was built without -ldflags.
func (b BuildInfo) versionLine(fallbackCommit string) string {
	if b.Version == "" {
		return ""
	}
	commit := b.Commit
	if commit == "" || commit == "unknown" {
		commit = fallbackCommit
	}
	if commit == "" {
		commit = "unknown"
	}
	return fmt.Sprintf("Heron AI v%s (%s/%s) commit=%s", b.Version, runtime.GOOS, runtime.GOARCH, commit)
}

// RunCLI executes one `heron eval` invocation. Everything is built into the
// binary: the tested engine is the executable currently running, and the run
// cases come from the directory the caller names — no environment variables
// point at scripts, interpreters or another binary.
func RunCLI(args []string, stdout, stderr io.Writer, info BuildInfo) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, UsageText)
		return ErrUnknownSubcommand
	}
	switch args[0] {
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, UsageText)
		return nil
	case "check":
		return runCheckCommand(args[1:], stdout)
	case "run":
		return runRunCommand(args[1:], stdout, stderr, info)
	case "results":
		return runResultsCommand(args[1:], stdout)
	case "view":
		return runViewCommand(args[1:], stdout)
	default:
		_, _ = fmt.Fprint(stderr, UsageText)
		return fmt.Errorf("%w: %s", ErrUnknownSubcommand, args[0])
	}
}

func runCheckCommand(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: heron eval check <cases-dir>")
	}
	cases, err := LoadCases(args[0])
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "ok: %d case(s) in %s\n", len(cases), args[0])
	for _, sample := range cases {
		detail := fmt.Sprintf("scaffold=%s", sample.Heron.Scaffold)
		if sample.Heron.Target != nil {
			name := sample.Heron.Target.Name
			if name == "" {
				name = "default"
			}
			detail += fmt.Sprintf("  target=%s:%s", sample.Heron.Target.Kind, name)
		}
		_, _ = fmt.Fprintf(stdout, "  %s  %s  checks=%d\n", sample.ID, detail, len(sample.Checks))
	}
	return nil
}

type runFlags struct {
	cases     string
	model     string
	arm       string
	epochs    int
	timeout   float64
	output    string
	workspace string
	config    string
}

func parseRunArgs(args []string) (runFlags, error) {
	flags := runFlags{}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if !strings.HasPrefix(arg, "--") {
			if flags.cases != "" {
				return flags, fmt.Errorf("unexpected argument %q", arg)
			}
			flags.cases = arg
			continue
		}
		name := strings.TrimPrefix(arg, "--")
		value := ""
		hasValue := false
		if hash := strings.Index(name, "="); hash >= 0 {
			value = name[hash+1:]
			name = name[:hash]
			hasValue = true
		}
		known := name == "model" || name == "arm" || name == "epochs" || name == "timeout" ||
			name == "output" || name == "workspace" || name == "config"
		if !known {
			return flags, fmt.Errorf("unknown flag --%s", name)
		}
		if !hasValue {
			if index+1 >= len(args) {
				return flags, fmt.Errorf("flag --%s needs a value", name)
			}
			index++
			value = args[index]
		}
		switch name {
		case "model":
			flags.model = value
		case "arm":
			flags.arm = value
		case "epochs":
			number, err := strconv.Atoi(value)
			if err != nil {
				return flags, fmt.Errorf("epochs must be a positive integer, got %q", value)
			}
			flags.epochs = number
		case "timeout":
			number, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return flags, fmt.Errorf("timeout must be a positive number, got %q", value)
			}
			flags.timeout = number
		case "output":
			flags.output = value
		case "workspace":
			flags.workspace = value
		case "config":
			flags.config = value
		}
	}
	if flags.cases == "" {
		return flags, errors.New("usage: heron eval run <cases-dir> [flags]")
	}
	return flags, nil
}

func runRunCommand(args []string, stdout, stderr io.Writer, info BuildInfo) error {
	flags, err := parseRunArgs(args)
	if err != nil {
		return err
	}
	casesDir, err := filepath.Abs(flags.cases)
	if err != nil {
		return err
	}
	cases, err := LoadCases(casesDir)
	if err != nil {
		return err
	}
	allUser := true
	for _, sample := range cases {
		if sample.Heron.Scaffold != "user" {
			allUser = false
			break
		}
	}
	workspaceDir, err := filepath.Abs(flags.workspace)
	if err != nil {
		return err
	}
	if flags.workspace == "" {
		workspaceDir, _ = filepath.Abs(".")
	}

	var config evalConfig
	model := flags.model
	var endpoint *ModelEndpoint
	configPath := ""
	if allUser {
		if model == "" {
			model = workspaceModelName(workspaceDir)
		}
		if model == "" {
			model = "workspace-config"
		}
	} else {
		config, configPath, err = loadEvalConfig(flags.config)
		if err != nil {
			return err
		}
		model, endpoint, err = resolveModel(config, flags.model)
		if err != nil {
			return err
		}
		if configPath != "" {
			_, _ = fmt.Fprintf(stderr, "config: %s\n", configPath)
		}
	}
	defaults, err := resolveRunDefaults(config, flags.arm, flags.epochs, flags.timeout, flags.output, allUser, workspaceDir)
	if err != nil {
		return err
	}
	output, err := filepath.Abs(defaults.Output)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil || executable == "" {
		return fmt.Errorf("cannot resolve the current executable: %v", err)
	}
	scaffoldsRoot := findScaffoldsRoot(casesDir)
	cwd, _ := os.Getwd()
	codeCommit, codeDirty := resolveCodeCommit(cwd, casesDir)
	opts := RunOptions{
		CasesDir:      casesDir,
		Cases:         cases,
		Workspace:     workspaceDir,
		Output:        output,
		Arm:           defaults.Arm,
		Model:         model,
		Endpoint:      endpoint,
		Epochs:        defaults.Epochs,
		Timeout:       time.Duration(defaults.Timeout * float64(time.Second)),
		VerifyTimeout: DefaultVerifyTimeout,
		Executable:    executable,
		Version:       info.versionLine(codeCommit),
		ScaffoldsRoot: scaffoldsRoot,
		CodeCommit:    codeCommit,
		CodeDirty:     codeDirty,
		CasesHash:     hashCaseSet(casesDir, scaffoldsRoot),
		ConfigPath:    configPath,
	}
	if _, err := Run(opts); err != nil {
		return err
	}
	summary, err := CollectResults(output, false)
	if err != nil {
		return err
	}
	var out strings.Builder
	PrintTable(&out, summary)
	_, _ = io.WriteString(stdout, out.String())
	return nil
}

func runResultsCommand(args []string, stdout io.Writer) error {
	wantJSON, wantDetail, runDir := false, false, ""
	for _, arg := range args {
		switch arg {
		case "--json":
			wantJSON = true
		case "--detail":
			wantDetail = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown flag %s", arg)
			}
			if runDir != "" {
				return errors.New("usage: heron eval results <run-dir> [--json] [--detail]")
			}
			runDir = arg
		}
	}
	if runDir == "" {
		return errors.New("usage: heron eval results <run-dir> [--json] [--detail]")
	}
	summary, err := CollectResults(runDir, wantDetail)
	if err != nil {
		return err
	}
	if wantJSON {
		data, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, string(data))
		return nil
	}
	var out strings.Builder
	PrintTable(&out, summary)
	if wantDetail {
		details, _ := summary["details"].([]map[string]any)
		PrintDetails(&out, details)
	}
	_, _ = io.WriteString(stdout, out.String())
	return nil
}

func runViewCommand(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: heron eval view <run-dir>")
	}
	summary, err := CollectResults(args[0], false)
	if err != nil {
		return err
	}
	var out strings.Builder
	PrintTable(&out, summary)
	_, _ = io.WriteString(stdout, out.String())
	return nil
}
