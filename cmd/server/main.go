package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"

	"github.com/heron-ai/heron-engine/internal/app"
	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/model"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// version and commit are stamped at build time (-ldflags "-X ..."). They are
// what /api/health and --version report, so a running deployment can be named
// without inspecting the binary or guessing from the install directory.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "knowledge" {
		runKnowledgeCLI(os.Args[2:])
		return
	}
	// teams is a definition-management command: it must run before any Flow
	// config is resolved, so listing installed packages works in a directory
	// that has no .agents/ yet.
	if len(os.Args) > 1 && os.Args[1] == "teams" {
		runTeamsCLI(os.Args[2:])
		return
	}
	// init is a definition-management command too: it must run before any Flow
	// config is resolved, which is exactly the state it is meant to leave behind.
	if len(os.Args) > 1 && os.Args[1] == "init" {
		runInitCLI(os.Args[2:])
		return
	}

	// skill reads and runs the packages built into the engine. It resolves no
	// Flow config: the definitions are in the binary, and a script runs in
	// whatever directory the caller is standing in.
	if len(os.Args) > 1 && os.Args[1] == "skill" {
		runSkillCLI(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sessions" {
		runSessionsCLI(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "gc" {
		runGCCLI(os.Args[2:])
		return
	}
	// notify sends one IM message with the settings.json im[] credentials and
	// resolves no Flow config.
	if len(os.Args) > 1 && os.Args[1] == "notify" {
		runNotifyCLI(os.Args[2:])
		return
	}
	// config reads the effective configuration snapshot the Config tool
	// reports, without building a runtime or resolving a provider.
	if len(os.Args) > 1 && os.Args[1] == "config" {
		runConfigCLI(os.Args[2:])
		return
	}
	// cron manages .agents/crons/<id>.yml through the same writer the Define
	// tool uses; it resolves no runtime or provider.
	if len(os.Args) > 1 && os.Args[1] == "cron" {
		runCronCLI(os.Args[2:])
		return
	}
	// eval runs the built-in evaluator and resolves no Flow config.
	if len(os.Args) > 1 && os.Args[1] == "eval" {
		runEvalCLI(os.Args[2:])
		return
	}

	prompt := flag.String("prompt", "", "Run one FlowTurn and exit")
	flow := flag.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	sessionID := flag.String("session", "", "Resume an existing FlowSession")
	modelOverride := flag.String("model", "", "Override the default model (models.json \"model\" field)")
	logLevel := flag.String("log-level", "", "Override log level (debug/info/warn/error)")
	maxRounds := flag.Int("max-rounds", 0, "Default max rounds for agents that do not set loop.max_rounds (0 = use settings)")
	jsonRPC := flag.Bool("json-rpc", false, "Run a long-lived JSON-RPC 2.0 server over stdin/stdout")
	inputFormat := flag.String("input-format", "", "Machine input format (stream-json)")
	outputFormat := flag.String("output-format", "", "Machine output format (stream-json)")
	serverURL := flag.String("server", "", "HTTP Heron server URL for stream-json client mode")
	port := flag.String("port", "", "HTTP server port (default: 8080)")
	serve := flag.Bool("serve", false, "Start HTTP server mode")
	imPlatform := flag.String("im", "", "Run the IM transport: \"all\" for every instance in settings.json, or a platform name")
	exitWithParent := flag.Bool("exit-with-parent", false,
		"Exit when the process that started this server exits; use it when a supervisor that may be killed starts the server")
	serveHost := flag.String("host", "", "HTTP server bind host (default: 127.0.0.1)")
	authToken := flag.String("auth-token", "", "Bearer token required by --serve (default: $HERON_SERVE_TOKEN)")
	listFlag := flag.Bool("list", false, "List sessions; pick one interactively to resume it")
	approveID := flag.String("approve", "", "Answer a pending approval of an existing session (requires --session)")
	denyID := flag.String("deny", "", "Refuse a pending approval of an existing session (requires --session)")
	versionFlag := flag.Bool("version", false, "Print version and exit")
	checkConfig := flag.Bool("check-config", false, "Load the flow/team/agent definitions, print each Team binding's lifecycle, and exit (0 = valid)")
	pprofFlag := flag.Bool("pprof", false, "Expose /debug/pprof/ on a loopback-only listener (default off)")
	flag.Usage = usage
	flag.Parse()

	if *versionFlag {
		fmt.Printf("Heron AI v%s (%s/%s) commit=%s\n", version, runtime.GOOS, runtime.GOARCH, commit)
		return
	}

	// --check-config validates configuration without building a provider or
	// touching a session. It is the pre-deployment gate: a binding that asks for
	// lifecycle isolated without inputs.user_message fails the load, and this is
	// where that shows up before an agent starts.
	if *checkConfig {
		os.Exit(checkConfigOnly(*flow))
	}

	// --list is a metadata command: it must run before any Flow config is
	// resolved, so it works in a directory without .agents/ and never reports a
	// missing flow. It is mutually exclusive with the session/prompt modes,
	// which are the two ways to run a turn.
	if *listFlag {
		if *sessionID != "" || *prompt != "" {
			fmt.Fprintln(os.Stderr, "Error: --list cannot be combined with --session or --prompt")
			os.Exit(1)
		}
		runList(*flow, *modelOverride, *logLevel, *maxRounds)
		return
	}

	if *jsonRPC && (*prompt != "" || *serve) {
		fmt.Fprintln(os.Stderr, "Error: --json-rpc cannot be combined with --prompt or --serve")
		os.Exit(1)
	}
	if (*inputFormat != "" || *outputFormat != "") &&
		(*prompt != "" || *serve || *jsonRPC) {
		fmt.Fprintln(os.Stderr, "Error: --input-format/--output-format cannot be combined with --prompt, --serve, or --json-rpc")
		os.Exit(1)
	}
	if *inputFormat == "stream-json" || *outputFormat == "stream-json" {
		if *inputFormat != "stream-json" || *outputFormat != "stream-json" {
			fmt.Fprintln(os.Stderr, "Error: stream-json requires both --input-format and --output-format")
			os.Exit(1)
		}
		streamFlowPath := resolveFlowPath(*flow)
		if streamFlowPath == "" || strings.TrimSpace(*serverURL) == "" {
			fmt.Fprintln(os.Stderr, "Error: stream-json requires --flow and --server")
			os.Exit(1)
		}
		runStreamJSONClient(streamFlowPath, *serverURL)
		return
	}

	// 配置文件补上 flow 与 exit-with-parent：这两项在同一工作区是稳定的，
	// 每次启动都重复一遍 flag 只会带来遗漏。命令行仍然优先。
	settingsSrv := config.NewConfigLoader(".").LoadServerSettings()
	if strings.TrimSpace(*flow) == "" && settingsSrv.Flow != "" {
		*flow = settingsSrv.Flow
	}
	if !*exitWithParent && settingsSrv.ExitWithParent {
		*exitWithParent = true
	}

	flowPath := resolveFlowPath(*flow)
	overrides := cliOverrides{model: *modelOverride, logLevel: *logLevel, maxRounds: *maxRounds}
	if *jsonRPC {
		if flowPath == "" {
			fmt.Fprintf(os.Stderr, "Error: %v\n", flowMissingError("--json-rpc"))
			os.Exit(1)
		}
		runJSONRPC(flowPath, overrides)
		return
	}

	// --serve 与 --im 可以共存：同一份 runtime 既对外提供 HTTP，也接 IM。
	// --im 单独出现时只跑 IM，不监听端口。
	if *serve {
		// 监听参数优先取命令行，其次 settings.json 的 server 段，最后才是内置默认。
		// IM 不看 flag：配置里写了就会挂上，命令行只用于按平台筛选。
		host := firstNonEmpty(*serveHost, settingsSrv.Host)
		port := firstNonEmpty(*port, portString(settingsSrv.Port))
		token := firstNonEmpty(*authToken, settingsSrv.Token)
		// The credential is for the person who started the server, so it is only
		// printed to a terminal. A start under a service unit redirects stdout to
		// a log file, and a settings-file token echoed there turns the file into
		// a second copy of the secret — one that never expires and reads easily.
		showToken := token != "" && isTerminal(os.Stdout)
		overrides.pprof = *pprofFlag
		startServer(flowPath, serveBindAddress(host), port, serveAuthToken(token), showToken, *exitWithParent, *imPlatform, overrides)
		return
	}
	if strings.TrimSpace(*imPlatform) != "" {
		startIM(flowPath, *imPlatform, overrides)
		return
	}
	if flowPath == "" {
		fmt.Fprintf(os.Stderr, "Error: %v\n", flowMissingError("this command"))
		os.Exit(1)
	}

	if *prompt != "" {
		runPrompt(flowPath, *sessionID, *prompt, overrides)
		return
	}
	// Answering a pending approval is its own mode: the terminal has no dialog, and
	// a parked session would otherwise have to be resumed through the HTTP API. One
	// flag is the smallest surface that makes `--prompt` output actionable.
	if *approveID != "" && *denyID != "" {
		fmt.Fprintln(os.Stderr, "Error: --approve and --deny are mutually exclusive")
		os.Exit(1)
	}
	if (*approveID != "" || *denyID != "") && *prompt != "" {
		fmt.Fprintln(os.Stderr, "Error: --approve/--deny cannot be combined with --prompt")
		os.Exit(1)
	}
	if *approveID != "" || *denyID != "" {
		id, approved := *approveID, true
		if id == "" {
			id, approved = *denyID, false
		}
		if *sessionID == "" {
			fmt.Fprintln(os.Stderr, "Error: --approve/--deny requires --session")
			os.Exit(1)
		}
		runApproval(flowPath, *sessionID, id, approved, overrides)
		return
	}
	runTUI(flowPath, overrides)
}

// runApproval answers one pending approval and renders the resumed turn with the
// same output as a normal prompt run, so a caller script does not need a second
// parser for the approval path.
func runTUI(flowPath string, o cliOverrides) {
	runTUIWithSession(flowPath, o, "")
}

// historyTurns projects sessionlist's reconstructed turns into the view
// package's display model, preserving each reply's team/agent identity.
// reconcileInterruptedSessions asks the runtime to mark what the previous
// process left unfinished. Deliberately detached from startup: the listener must
// come up first, and the replay cost is paid once, in the background, instead of
// on the first request.
func reconcileInterruptedSessions(runtime types.FlowRuntime) {
	reconciler, ok := runtime.(types.InterruptedReconciler)
	if !ok {
		return
	}
	// A short pause keeps the reconciler out of the way of the first requests a
	// client sends right after the port opens.
	time.Sleep(2 * time.Second)
	// Only a session that could still owe a turn needs this scan: replaying every
	// transcript to find that most of them ended normally is what made startup
	// memory grow with history.
	sessions, err := sessionlist.ListPending(storage.NewFileStore("."), sessionlist.SessionsDir)
	if err != nil {
		logging.Warn("startup reconcile could not list sessions", map[string]any{"error": err.Error()})
		return
	}
	ids := make([]string, 0, len(sessions))
	for _, session := range sessions {
		ids = append(ids, session.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if marked := reconciler.ReconcileInterrupted(ctx, ids); marked > 0 {
		logging.Info("startup reconcile marked interrupted sessions", map[string]any{"count": marked})
	}
}

func historyTurns(turns []sessionlist.Turn) []view.HistoryTurn {
	out := make([]view.HistoryTurn, 0, len(turns))
	for _, t := range turns {
		msgs := make([]view.HistoryMessage, 0, len(t.Messages))
		for _, m := range t.Messages {
			msgs = append(msgs, view.HistoryMessage{
				TeamID:  m.TeamID,
				CallID:  m.CallID,
				AgentID: m.AgentID,
				Reply:   m.Reply,
				Ops:     historyOps(m.Ops),
			})
		}
		out = append(out, view.HistoryTurn{Input: t.Input, Messages: msgs, Usage: t.Usage})
	}
	return out
}

func historyOps(ops []sessionlist.Operation) []view.OpOutput {
	if len(ops) == 0 {
		return nil
	}
	out := make([]view.OpOutput, 0, len(ops))
	for _, op := range ops {
		out = append(out, view.OpOutput{
			Kind:     op.Kind,
			Subject:  op.Subject,
			ExitCode: op.ExitCode,
			Failed:   op.Failed,
		})
	}
	return out
}

// runTUIWithSession is runTUI with an optional session to resume. A non-empty
// sessionID seeds the runner, so the first input continues that FlowSession
// instead of starting a new one (the --list → pick → resume path).
func runTUIWithSession(flowPath string, o cliOverrides, sessionID string) {
	ctx := context.Background()
	bundle, modelName, err := buildCurrentRuntime(ctx, flowPath, o)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building runtime: %v\n", err)
		os.Exit(1)
	}

	runner := &sessionFlowRunner{
		runtime:      bundle.Flow,
		flowID:       bundle.Definitions.Flow.ID,
		sessions:     bundle.Sessions,
		sessionID:    sessionID,
		files:        bundle.Files,
		definitions:  bundle.Definitions,
		store:        bundle.DefinitionStore,
		knowledge:    bundle.KnowledgeDigest,
		models:       bundle.ModelPool,
		defaultModel: bundle.ModelDefault,
	}
	if bundle.DefinitionStore != nil {
		runner.writer = definitions.NewWriter(bundle.DefinitionStore)
	}
	model := view.NewTUIModel(
		bundle.Definitions.Flow.ID,
		modelName,
		len(bundle.Definitions.Agents),
		len(bundle.Definitions.Flow.Teams),
		runner,
	)
	model.SetTeams(flowTeamNames(bundle.Definitions))
	model.SetSessionID(sessionID)
	model.LoadDraft()
	// Load persisted input history so ↑/↓ reach earlier inputs across restarts,
	// not just the ones typed in this process.
	model.LoadHistory()
	// Resuming an existing session: show its prior turns. The model's *context*
	// is already replayed by the engine, but the TUI display starts blank, so
	// without this the user sees an empty screen for a conversation the model
	// remembers. Failures here are non-fatal — the session still resumes.
	if sessionID != "" {
		if turns, err := sessionlist.History(storage.NewFileStore("."), filepath.Join(sessionlist.SessionsDir, sessionID)); err == nil {
			model.SeedHistory(historyTurns(turns))
		}
	}
	// Mouse capture starts off so a plain drag selects text natively in the
	// terminal; /mouse turns it on when wheel scrolling is wanted, which also
	// hands drag events to the TUI (Shift/Option+drag selects then).
	if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	// The exit hint inside View() is drawn on the alternate screen, which is
	// torn down on quit, so the user never sees it. Print it to the real
	// terminal after the program returns. runner.sessionID is authoritative:
	// it holds the id whether the session was resumed or created this run.
	if id := runner.sessionID; id != "" {
		fmt.Printf("Goodbye!  Resume with: heron --session %s\n", id)
	}
	if err := bundle.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: error shutting down runtime: %v\n", err)
	}
}

// runSessionsCLI dispatches `heron sessions search|reindex|delete`.
func runList(flowPath, modelOverride, logLevel string, maxRounds int) {
	sessions, err := sessionlist.List(storage.NewFileStore("."), sessionlist.SessionsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading sessions: %v\n", err)
		os.Exit(1)
	}
	if len(sessions) == 0 {
		fmt.Println("暂无会话")
		return
	}

	interactive := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
	if !interactive {
		if err := view.RenderSessionsText(os.Stdout, sessions); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing session list: %v\n", err)
			os.Exit(1)
		}
		return
	}

	picker := view.NewSessionPicker(sessions)
	// Read the selection off the model Run returns: bubbletea owns the model it
	// runs, so relying on the pointer passed in can miss the final state.
	finalModel, err := tea.NewProgram(picker).Run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Session picker error: %v\n", err)
		os.Exit(1)
	}
	chosen := ""
	if m, ok := finalModel.(*view.SessionPicker); ok {
		chosen = m.Chosen()
	}
	if chosen == "" {
		return // user cancelled
	}

	overrides := cliOverrides{model: modelOverride, logLevel: logLevel, maxRounds: maxRounds}
	resolved := resolveFlowPath(flowPath)
	if resolved == "" {
		fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required to resume a session")
		fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
		os.Exit(1)
	}
	runTUIWithSession(resolved, overrides, chosen)
}

// usage prints the flag help with GNU-style double dashes. Go's flag package
// renders `-name` and accepts both `-name` and `--name` on input; the stored
// name never carries a dash, so the prefix is added here for display only.
// Overriding Usage changes presentation, not parsing, so single-dash callers
// keep working.
func usage() {
	printUsage(flag.CommandLine)
}

// printUsage is usage() against an explicit FlagSet, so the formatting is
// testable without the process-global CommandLine.
func printUsage(fs *flag.FlagSet) {
	out := fs.Output()
	// Writes to the FlagSet's output (os.Stderr by default) are best-effort:
	// usage is the last thing printed before the process exits, and a failed
	// write has nothing to report it to.
	_, _ = fmt.Fprintf(out, "Usage: %s [options]\n\n", filepath.Base(os.Args[0]))
	_, _ = fmt.Fprintln(out, "Commands:")
	for _, c := range [][2]string{
		{"knowledge", "learn, browse and curate the knowledge base"},
		{"teams", "list, install, remove and export team packages"},
		{"init", "create a starter workspace"},
		{"skill", "list and run the built-in Skills"},
		{"sessions", "search, reindex and delete sessions"},
		{"gc", "clean derived runtime data under .agents/data"},
		{"eval", "validate, run and inspect evaluation cases"},
		{"notify", "send one IM message using settings.json im[]"},
		{"config", "show the effective configuration snapshot as JSON"},
		{"cron", "list, add and remove cron definitions"},
	} {
		_, _ = fmt.Fprintf(out, "  %s\n        %s\n", c[0], c[1])
	}
	_, _ = fmt.Fprintln(out, "\nOptions:")
	fs.VisitAll(func(f *flag.Flag) {
		name := "--" + f.Name
		if label := flagTypeLabel(f); label != "" {
			name += " " + label
		}
		_, _ = fmt.Fprintf(out, "  %s\n        %s\n", name, f.Usage)
	})
}

// flagTypeLabel returns the placeholder shown after a flag name ("" for
// booleans). Go's flag package exposes the concrete pointer type through
// Value; reflect names it "string"/"int"/"bool". Anything unrecognised falls
// back to "value", which is harmless for display.
func flagTypeLabel(f *flag.Flag) string {
	if boolFlag, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && boolFlag.IsBoolFlag() {
		return ""
	}
	t := reflect.TypeOf(f.Value)
	if t == nil || t.Kind() != reflect.Pointer {
		return "value"
	}
	switch t.Elem().Kind() {
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int64:
		return "int"
	case reflect.Bool:
		return ""
	}
	return "value"
}

type cliOverrides struct {
	model     string
	logLevel  string
	maxRounds int
	// pprof turns on the loopback-only /debug/pprof/ listener for --serve.
	pprof bool
}

func buildCurrentRuntime(ctx context.Context, flowPath string, o cliOverrides, options ...app.BuildOption) (*app.RuntimeBundle, string, error) {
	var resolved ModelsConfig
	definitions, provider, err := buildProvider(ctx, flowPath, o.model, &resolved)
	if err != nil {
		return nil, "", err
	}
	applyMaxRounds(&definitions.Limits, o.maxRounds)
	// The CLI override is also handed to the runtime as a separate overlay:
	// after a reload, definitions.Limits comes from settings.json again and
	// the override must still win.
	limitOverrides := types.RuntimeLimits{}
	applyMaxRounds(&limitOverrides, o.maxRounds)
	// The store freezes the absolute config root and flow path so a later
	// reload re-reads the same files regardless of cwd. Everything the runtime
	// does today is cwd-relative; resolving here, once, is what makes the
	// reload path independent of the process's working directory.
	absFlow, err := filepath.Abs(flowPath)
	if err != nil {
		return nil, "", fmt.Errorf("resolve flow path %q: %w", flowPath, err)
	}
	store := types.NewDefinitionStore(definitions, config.ConfigRootForFlow(absFlow), absFlow)
	options = append(options, app.WithCapabilityModels(resolved.Capabilities), app.WithLimitOverrides(limitOverrides))
	bundle, err := app.BuildRuntime(ctx, store, provider, ".", o.logLevel, options...)
	if err != nil {
		return nil, "", err
	}
	// Publish the registry the process built. The config page cannot derive
	// this from models.json: a catalog-discovered model never gets written
	// there, so re-reading the file would under-report what is selectable.
	bundle.ModelDefault = provider.DefaultModel()
	bundle.ModelPool = modelProfileNames(provider)
	bundle.ModelProfiles = provider.Profiles()
	bundle.ModelDiscovery = resolved.Discovery
	bundle.ModelOrigins = resolved.Origins
	return bundle, provider.DefaultModel(), nil
}

// modelProfileNames lists the model names the router registered, sorted so the
// page's output is stable across restarts.
func modelProfileNames(provider *model.ProviderRouter) []string {
	profiles := provider.Profiles()
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// applyMaxRounds overrides MaxAgentRounds when maxRounds is positive.
// checkConfigOnly loads the same definitions the runtime loads and prints the
// resolved lifecycle of every Team binding. Exit code 0 means the configuration
// is valid; 1 prints the loader's error.
// printBuiltinSkillWarnings names built-in Agents whose Skills this workspace
// does not provide. The load still succeeds — the engine owes the workspace no
// files — but the Agent runs with less than it declares, and silence there looks
// like the Skill was never meant to be used.
