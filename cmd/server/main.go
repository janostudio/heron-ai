package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"

	"github.com/adrg/frontmatter"
	"github.com/heron-ai/heron-engine/internal/app"
	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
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
func runApproval(flowPath, sessionID, approvalID string, approved bool, o cliOverrides) {
	ctx := context.Background()
	bundle, modelName, err := buildCurrentRuntime(ctx, flowPath, o)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building runtime: %v\n", err)
		os.Exit(1)
	}
	flowRuntime, ok := bundle.Flow.(types.ApprovalFlowRuntime)
	if !ok {
		fmt.Fprintln(os.Stderr, "Error: approval resume is not configured for this runtime")
		shutdownAndExit(bundle, 1)
	}
	reason := ""
	if !approved {
		reason = "denied on the command line"
	}
	result, err := flowRuntime.ResumeApproval(ctx, sessionID, approvalID, approved, reason)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resuming approval: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	if err := writePromptResult(os.Stdout, bundle.Definitions.Flow.ID, modelName, result); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing result: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	if err := bundle.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: error shutting down runtime: %v\n", err)
	}
}

// flowMissingError is what every mode says when it has no Flow to run.
//
// The remedy it names is `heron init`, not a --flow path: creating a workspace
// is a step with its own command and its own preset, and running a directory is
// not supposed to invent one on the way past.
func flowMissingError(mode string) error {
	return fmt.Errorf("no Flow config found for %s: run `heron init` in this directory to create a workspace, or pass --flow <path>", mode)
}

func resolveFlowPath(flowPath string) string {
	if flowPath != "" {
		return flowPath
	}
	for _, candidate := range []string{
		".agents/flows/default.yml",
		".agents/flows/default.yaml",
	} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func startServer(flowPath, host, port, token string, showToken, exitWithParent bool, imPlatform string, o cliOverrides) {
	// Before anything can fail: a serve that dies during load used to leave one
	// line on stderr and nothing in .agents/data/logs, so "it never came up" and
	// "it was never started" looked the same afterwards.
	bootLogger := installBootstrapLogger(o.logLevel)

	// Serving is not the same job as setting a workspace up: a directory with no
	// Flow gets the command that creates one, not a workspace written on the way
	// past. `heron init` is the only thing that decides what a new workspace
	// contains.
	if flowPath == "" {
		failServe(bootLogger, "no-flow", map[string]any{"host": host, "port": port}, flowMissingError("--serve"))
	}
	// Built-in skills are read from the binary, so there is nothing to install
	// before the runtime reads them: see builtin.SkillScheme.
	// Exposure is decided before the runtime is built: a refused bind must
	// not leave a half-started engine behind.
	if err := validateServeExposure(host, token); err != nil {
		failServe(bootLogger, "refused-exposure", map[string]any{
			"host": host,
			"hint": "pass --auth-token (or HERON_SERVE_TOKEN) to require a bearer token, or keep the default --host 127.0.0.1",
		}, err)
	}

	// Serve is the only shape whose process outlives its turns and whose event
	// stream a client can follow, so it is the only one that exposes the
	// wake-up tools. Everywhere else the model never sees them.
	bundle, _, err := buildCurrentRuntime(context.Background(), flowPath, o, app.WithWakeupTools(true))
	if err != nil {
		failServe(bootLogger, "build-runtime", map[string]any{"flow": flowPath}, err)
	}

	handler := view.NewRuntimeHandlerWithSessionsAndTasks(
		bundle.Flow,
		bundle.Sessions,
		bundle.Tasks,
		bundle.TaskControl,
	)
	handler.SetFileStore(bundle.Files)
	handler.SetBuildInfo(view.BuildInfo{Version: version, Commit: commit})
	// One lifetime for every long-lived response: the lifecycle cancels this
	// when the process starts going away, so the event stream ends instead of
	// holding the shutdown drain open.
	serviceCtx, stopStreams := context.WithCancel(context.Background())
	handler.SetServiceContext(serviceCtx)
	// The preview panel reads through the same backend the tools use: one set of
	// path rules, one set of read roots.
	handler.SetWorkspace(bundle.Workspace)
	handler.WithModelPool(bundle.ModelDefault, bundle.ModelPool, bundle.ModelProfiles)
	handler.SetModelDiscovery(bundle.ModelDiscovery)
	handler.SetModelOrigins(bundle.ModelOrigins)
	handler.SetDefinitionStore(bundle.DefinitionStore)
	if bundle.DefinitionStore != nil {
		handler.SetDefinitionWriter(definitions.NewWriter(bundle.DefinitionStore))
	}
	mux := http.NewServeMux()
	// Sessions: GET lists, POST starts a new one. Everything that acts on one
	// session lives under /api/sessions/{id}/ so its scope is in the path.
	mux.HandleFunc("/api/sessions", handler.HandleRun)
	mux.HandleFunc("PATCH /api/sessions/{id}", handler.HandlePatchSession)
	// A turn: 202 by default, the turn's events arrive on the session stream;
	// ?wait=1 runs the turn in the request and answers with its result.
	mux.HandleFunc("POST /api/sessions/{id}/turns", handler.HandleTurns)
	// Session record: one endpoint for the timeline, the execution tree and the
	// derived counts. Reading history must not touch live turn state, so it
	// serves from the file store rather than through the runtime.
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	// The execution tree the tree and waterfall views draw. It is left out of
	// the record page so a transcript does not download a graph it never shows.
	mux.HandleFunc("GET /api/sessions/{id}/nodes", handler.HandleSessionNodes)
	// One turn's events, whole: the record page sends a long turn folded and
	// this is where its process comes from.
	mux.HandleFunc("GET /api/sessions/{id}/turns/{turn_id}/events", handler.HandleTurnEvents)
	// The same events, paired into spans: where the time went, without asking a
	// client to derive it from a flat sequence.
	mux.HandleFunc("GET /api/sessions/{id}/trace", handler.HandleTrace)
	// Configuration graph plus per-session execution state. The event stream
	// can only show what already ran; this is what lets a board show the Teams
	// that have not started yet.
	mux.HandleFunc("GET /api/sessions/{id}/topology", handler.HandleTopology)
	mux.HandleFunc("GET /api/sessions/{id}/status", handler.HandleStatus)
	mux.HandleFunc("GET /api/sessions/{id}/state", handler.HandleResult)
	mux.HandleFunc("GET /api/sessions/{id}/stream", handler.HandleStream)
	mux.HandleFunc("GET /api/sessions/{id}/recovery", handler.HandleRecoveryStatus)
	mux.HandleFunc("POST /api/sessions/{id}/recovery", handler.HandleRecover)
	mux.HandleFunc("POST /api/sessions/{id}/resume", handler.HandleResume)
	mux.HandleFunc("POST /api/sessions/{id}/approvals", handler.HandleApproval)
	mux.HandleFunc("POST /api/sessions/{id}/cancel", handler.HandleCancel)
	mux.HandleFunc("POST /api/sessions/{id}/recall", handler.HandleRecall)
	// A person closes an isolated instance they started: it keeps its transcript
	// and records, and stops counting toward the session's open-instance limit.
	mux.HandleFunc("POST /api/sessions/{id}/tasks/{task_key}/close", handler.HandleCloseTask)
	// The settings the page shows behind its config entry: limits, the log
	// destination, tool switches, model ids and the Flow graph. Credentials and
	// environment values are not part of the answer. PATCH edits the fields the
	// page can change; the file is merged, so the rest of it survives.
	mux.HandleFunc("PUT /api/agents/{id}/model", handler.HandleAgentModelUpdate)
	mux.HandleFunc("PUT /api/models/default", handler.HandleDefaultModelUpdate)
	mux.HandleFunc("POST /api/feedback", handler.HandleFeedback)
	mux.HandleFunc("GET /api/config", handler.HandleConfig)
	mux.HandleFunc("PATCH /api/config", handler.HandleConfigUpdate)
	// Readiness for an embedding client: it starts sending work only after the
	// engine reports it has a runtime, and the counts tell an operator whether
	// the timers survived a restart.
	mux.HandleFunc("/api/health", handler.HandleHealth)
	// Attachments live on disk; the page cannot read a workspace path, so the
	// bytes have to come back over HTTP for an image to be visible at all.
	mux.HandleFunc("/api/media", handler.HandleMedia)
	// One window of one file for the preview panel. Reads through the workspace
	// backend, so it can open exactly what a file tool could open.
	mux.HandleFunc("GET /api/preview", handler.HandlePreview)
	// The panel starts from a place it can walk, not from a path the reader has
	// to remember: the workspace root plus whatever read roots this deployment
	// already granted the file tools.
	mux.HandleFunc("GET /api/preview/roots", handler.HandlePreviewRoots)
	mux.HandleFunc("GET /api/preview/list", handler.HandlePreviewList)
	mux.HandleFunc("GET /api/preview/raw", handler.HandlePreviewRaw)
	// Asynchronous Tool tasks: state, cancel, and one task's SSE stream.
	mux.HandleFunc("GET /api/tool-tasks/{task_id}", handler.HandleTaskStatus)
	mux.HandleFunc("POST /api/tool-tasks/{task_id}/cancel", handler.HandleTaskCancel)
	mux.HandleFunc("GET /api/tool-tasks/{task_id}/stream", handler.HandleTaskStream)
	// Process counters in Prometheus text format. A long turn gives no signal
	// while it runs; these numbers answer "is anything moving" without reading
	// session files. Local to the process: a restart resets them.
	mux.HandleFunc("/metrics", handleMetrics)
	// The page. Everything unmatched falls here and resolves inside the embed
	// FS, so a traversal attempt can only 404.
	mux.HandleFunc("/", handler.HandleWebStatic)

	// A restart leaves the sessions the previous process was running at whatever
	// status it wrote last, and no reader can tell that apart from a turn in
	// flight. Marking them once turns "stuck" into "interrupted, with a way
	// forward". Background on purpose: the listener comes up first.
	go reconcileInterruptedSessions(bundle.Flow)

	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		port = "8080"
	}

	// Every route of this server can start an Agent turn, which runs Bash on
	// this host. A token is mandatory once the listener leaves loopback; on
	// loopback it is optional, so the local TUI/bridge keeps working
	// unchanged.
	//
	// The token guards the API, not the page: the viewer shell and /api/health
	// stay open so a browser can load the page and be asked for the token.
	// openWithoutToken is the list, and it fails closed for anything else under
	// /api/.
	// Authentication first, then the method guard, then the body cap: an
	// unauthenticated caller should not learn which methods a path accepts, and
	// a request that is refused for its method should not be buffered first.
	api := requireBearerToken(token, withMethodGuard(withBodyLimit(maxRequestBodyBytes, mux)))

	printServeEndpoint(os.Stdout, host, port, token, showToken, localIPv4s())
	// No read/write deadline: /api/sessions/stream is a long-lived SSE
	// connection that a write deadline would cut mid-stream. The header
	// timeout is enough to keep a stalled handshake from holding a slot.
	server := &http.Server{
		Addr: net.JoinHostPort(host, port),
		// One line per request, and a panic boundary: the handlers log nothing
		// themselves, so without this a refused or failed request leaves no
		// trace at all.
		Handler:           view.WithAccessLog(api),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// IM 与 HTTP 共用同一个 runtime：会话、事件流与审批都是同一份状态。
	// 是否挂载由 settings.json 决定，不看 flag：配置里写了 im 就应该生效，
	// --im 只用于按平台筛选。没配 im 时 startIMWithBundle 返回 nil。
	imEngine, imErr := startIMWithBundle(bundle, flowPath, imPlatform)
	if imErr != nil {
		failServe(bootLogger, "im-start", map[string]any{"platform": imPlatform}, imErr)
	}

	newServeLifecycle(server, bundle, stopStreams).run(exitWithParent)

	if imEngine != nil {
		imEngine.Stop()
	}
}

// shutdownAndExit closes the runtime before exiting.
//
// os.Exit skips deferred cleanup, and an MCP server started with
// transport=stdio is a child process: without this close it outlives heron and
// keeps running with no owner. Every exit path that owns a bundle goes through
// here rather than calling os.Exit directly.
// firstNonEmpty 返回第一个非空值，用于命令行 > 配置 > 默认的优先级。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func portString(port int) string {
	if port <= 0 {
		return ""
	}
	return strconv.Itoa(port)
}

func shutdownAndExit(bundle *app.RuntimeBundle, code int) {
	if bundle != nil {
		if err := bundle.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: error shutting down runtime: %v\n", err)
		}
	}
	os.Exit(code)
}

func runPrompt(flowPath, sessionID, prompt string, o cliOverrides) {
	ctx := context.Background()
	bundle, modelName, err := buildCurrentRuntime(ctx, flowPath, o)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building runtime: %v\n", err)
		os.Exit(1)
	}

	promptTarget, _, _ := flowtarget.Cut(prompt)
	result, err := executeFlowTurn(ctx, bundle.Flow, bundle.Definitions.Flow.ID, sessionID, prompt, promptTarget, "", false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error running FlowTurn: %v\n", err)
		shutdownAndExit(bundle, 1)
	}

	if err := writePromptResult(os.Stdout, bundle.Definitions.Flow.ID, modelName, result); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing result: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	// The successful path exits normally, so this close is what a `--prompt`
	// run needs: one turn, then the MCP child processes are reaped.
	if err := bundle.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: error shutting down runtime: %v\n", err)
	}
}

// writePromptResult renders the human-readable `--prompt` output. It shares
// aggregateTeamUsage with the JSON-RPC result so both transports report the
// same token totals.
func writePromptResult(w io.Writer, flowID, modelName string, result types.FlowTurnResult) error {
	var errs []error
	printf := func(format string, args ...any) {
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			errs = append(errs, err)
		}
	}
	printf("Flow: %s\n", flowID)
	printf("Model: %s\n", modelName)
	printf("FlowSession: %s\n", result.Session.ID)
	printf("Status: %s\n", result.Session.Status)
	// A parked turn is not an error and not a finished answer: it is a question.
	// Printing only the status left the operator with no way to learn the approval
	// id, and --prompt exits immediately afterwards, so the question would sit
	// unanswered until the session was resumed by hand.
	for _, pending := range result.PendingApprovals {
		printf("Approval needed: %s — %s\n", pending.ToolName, pending.Reason)
		printf("  approval id: %s\n", pending.RequestID)
		printf("  this turn is parked, not failed: answer it with `--approve %s --session %s`, "+
			"or POST /api/sessions/%s/approvals on a --serve instance\n", pending.RequestID, result.Session.ID, result.Session.ID)
	}
	if usage := aggregateTeamUsage(result.TeamResults); usage.TotalTokens > 0 {
		printf("Tokens: %d (prompt %d, completion %d)\n", usage.TotalTokens, usage.PromptTokens, usage.CompletionTokens)
		// How much of the prompt the provider served from its cache. Without it
		// the numbers below look the same whether the stable prefix was reused
		// or billed again in full.
		hit := usage.CacheHitTokens()
		if hit > 0 {
			prompted := hit + usage.PromptCacheMissTokens
			if usage.PromptCacheMissTokens == 0 {
				prompted = usage.PromptTokens
			}
			if prompted > 0 {
				printf("Cache: %d of %d prompt tokens (%.1f%%)\n",
					hit, prompted, float64(hit)/float64(prompted)*100)
			}
		}
	}
	if reply := replyForCaller(result); strings.TrimSpace(reply) != "" {
		printf("\n%s\n", reply)
	}
	for _, record := range result.Records {
		printf("\n[%s] %s\n", record.Name, record.Summary)
	}
	return errors.Join(errs...)
}

// extractSharedRecords collects every SharedRecord published to a session's
// event timeline. Each session.record.published event carries its record under
// payload["record"]; after JSON round-trip the record value is a map[string]any
// that must be re-marshaled back into types.SharedRecord.
func extractSharedRecords(replay *storage.SessionReplay) []types.SharedRecord {
	if replay == nil {
		return nil
	}
	var records []types.SharedRecord
	for _, event := range replay.Events {
		if event.Type != types.EventSharedRecordPublished {
			continue
		}
		raw, ok := event.Payload["record"]
		if !ok {
			continue
		}
		data, err := json.Marshal(raw)
		if err != nil {
			continue
		}
		var record types.SharedRecord
		if err := json.Unmarshal(data, &record); err != nil {
			continue
		}
		records = append(records, record)
	}
	return records
}

// recordsToSources converts SharedRecords into the text fragments the
// KnowledgeSummarizer expects, mirroring the summary command's source building.
func recordsToSources(records []types.SharedRecord) []string {
	sources := make([]string, 0, len(records))
	for _, r := range records {
		name := strings.TrimSpace(r.Name)
		summary := strings.TrimSpace(r.Summary)
		switch {
		case name == "" && summary == "":
			continue
		case name == "":
			sources = append(sources, summary)
		case summary == "":
			sources = append(sources, name)
		default:
			sources = append(sources, fmt.Sprintf("[%s] %s", name, summary))
		}
	}
	return sources
}

// runLearnCLI parses `heron knowledge <session-id> [--flow] [--model]` and
// dispatches to learnOneSession. The scope is no longer a command-line flag:
// knowledge is layered by the event source it came from (flow/team/agent).
func runLearnCLI(args []string) {
	fs := flag.NewFlagSet("learn", flag.ExitOnError)
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	modelOverride := fs.String("model", "", "Override the default model (models.json \"model\" field)")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: heron knowledge <session-id> [--flow <path>] [--model <name>]")
		os.Exit(1)
	}
	sessionID := fs.Arg(0)

	flowPath := resolveFlowPath(*flow)
	if flowPath == "" {
		fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required")
		fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
		os.Exit(1)
	}

	if err := learnOneSession(sessionID, flowPath, *modelOverride); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// learnAllSessions enumerates every session directory and incrementally learns
// each one (skipping sessions with no new events since their last checkpoint).
func learnAllSessions(flowPath, modelOverride string) error {
	ctx := context.Background()
	files := storage.NewFileStore(".")
	progress := knowledge.NewLearnProgress(files, filepath.Join(".agents", "knowledge"))

	names, err := files.List(filepath.Join(".agents", "data", "sessions"))
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	learned := 0
	for _, name := range names {
		sessionID := strings.TrimSpace(name)
		if sessionID == "" {
			continue
		}
		changed, err := learnOneSessionWithFiles(ctx, files, progress, sessionID, flowPath, modelOverride)
		if err != nil {
			return fmt.Errorf("learn session %q: %w", sessionID, err)
		}
		if changed {
			learned++
		}
	}
	fmt.Printf("Learned %d session(s).\n", learned)
	return nil
}

// learnOneSession is the entry point for `heron knowledge <sid>`. It builds the
// model provider then delegates to the shared incremental learning path.
func learnOneSession(sessionID, flowPath, modelOverride string) error {
	ctx := context.Background()
	files := storage.NewFileStore(".")
	progress := knowledge.NewLearnProgress(files, filepath.Join(".agents", "knowledge"))

	if _, err := learnOneSessionWithFiles(ctx, files, progress, sessionID, flowPath, modelOverride); err != nil {
		return err
	}
	return nil
}

// learnOneSessionWithFiles incrementally learns one session: it reads the
// session's events beyond the recorded last_seq, groups them by source layer,
// distills each layer into one or more knowledge entries, saves them, and
// advances the checkpoint. It returns true when new knowledge was produced.
func learnOneSessionWithFiles(
	ctx context.Context,
	files storage.FileStore,
	progress *knowledge.LearnProgress,
	sessionID, flowPath, modelOverride string,
) (bool, error) {
	if strings.TrimSpace(sessionID) == "" {
		return false, fmt.Errorf("session id is required")
	}

	definitions, provider, err := buildProvider(ctx, flowPath, modelOverride)
	if err != nil {
		return false, err
	}

	sessions := storage.NewJSONLSessionWriter(files)
	replay, err := sessions.Replay(ctx, sessionID)
	if err != nil {
		return false, fmt.Errorf("replay session %q: %w", sessionID, err)
	}

	lastSeq, err := progress.LastSeq(sessionID)
	if err != nil {
		return false, err
	}

	// Filter to events beyond the checkpoint.
	var newEvents []storage.SessionEvent
	for _, event := range replay.Events {
		if event.Seq > lastSeq {
			newEvents = append(newEvents, event)
		}
	}
	if len(newEvents) == 0 {
		fmt.Printf("Session %q: no new events, skipped.\n", sessionID)
		return false, nil
	}

	sources := eventsToLayeredSources(newEvents)
	if len(sources) == 0 {
		// Nothing distillable, but still advance the checkpoint so we don't
		// re-process these events next time.
		if err := progress.Update(sessionID, replay.LastSeq); err != nil {
			return false, err
		}
		fmt.Printf("Session %q: no distillable events, checkpoint advanced.\n", sessionID)
		return false, nil
	}

	summarizer := knowledge.NewKnowledgeSummarizer(provider, definitions.Knowledge.SummaryModel)
	docs, err := summarizer.SummarizeLayered(ctx, sources)
	if err != nil {
		return false, fmt.Errorf("summarize knowledge: %w", err)
	}

	store := knowledge.NewMarkdownStore(files, filepath.Join(".agents", "knowledge"))
	// Owners known for this batch of sources, which is what lets a distilled
	// private scope become a path the loader accepts. The summarizer is told
	// them so it can copy one into the frontmatter; this map is the fallback
	// for when it does not, so the entry is downgraded to flow rather than
	// written with a private scope that names nobody.
	owners := sourceOwners(sources)
	saved := 0
	for _, md := range docs {
		entry, parseErr := parseKnowledgeMarkdown(md, sessionID, "")
		if parseErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: skip unparsable knowledge: %v\n", parseErr)
			continue
		}
		entry = withKnowledgeOwner(entry, owners["agent"], owners["team"])
		// Dedup: skip if an active entry already matches by keyword.
		if dup, dupErr := store.FindDuplicate(ctx, entry); dupErr == nil && dup != nil {
			fmt.Printf("Knowledge already exists (matches %q), skipped.\n", dup.ID)
			continue
		}
		savedEntry, saveErr := store.UpsertActive(ctx, entry)
		if saveErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: save knowledge: %v\n", saveErr)
			continue
		}
		fmt.Printf("Knowledge learned: %s [%s] (version %d)\n", savedEntry.ID, savedEntry.Scope.Type, savedEntry.Version)
		saved++
	}

	if err := progress.Update(sessionID, replay.LastSeq); err != nil {
		return false, err
	}
	return saved > 0, nil
}

// eventLayer names the execution layer an event belongs to, which is what the
// layered summarizer reports on. The mapping is explicit rather than
// prefix-based: every event type now lives in the `session.` namespace, so a
// prefix no longer says which layer produced it.
func eventLayer(eventType string) string {
	switch eventType {
	case types.EventFlowSessionCreated, types.EventFlowSessionUpdated,
		types.EventFlowTurnStarted, types.EventFlowTurnEnded,
		types.EventSharedRecordPublished, types.EventSharedRecordConsumed,
		types.EventRecoveryRequested, types.EventRecoveryCompleted,
		types.EventMailboxMessageEnqueued, types.EventMailboxMessageClaimed,
		types.EventMailboxMessageDelivered, types.EventMailboxMessageDead,
		types.EventMailboxBatchDispatched,
		types.EventWakeupCreated, types.EventWakeupFired, types.EventWakeupSkipped,
		types.EventWakeupCancelled, types.EventWakeupExpired:
		return "flow"
	case types.EventTeamSessionCreated, types.EventTeamSessionUpdated,
		types.EventTeamTurnStarted, types.EventTeamTurnEnded,
		types.EventApprovalRequested, types.EventApprovalResolved,
		types.EventCommandTurnStarted, types.EventCommandTurnCompleted,
		types.EventWebhookTurnStarted, types.EventWebhookTurnCompleted:
		return "team"
	case types.EventAgentSessionCreated, types.EventAgentSessionUpdated,
		types.EventAgentTurnStarted, types.EventAgentTurnCompleted,
		types.EventAgentTurnWaitingInput, types.EventAgentTurnWaitingTool,
		types.EventAgentTurnWaitingApproval,
		types.EventAgentModelResponse, types.EventAgentFeedback,
		types.EventToolCallStarted, types.EventToolCallCompleted,
		types.EventToolCallFailed, types.EventContextCompacted:
		return "agent"
	default:
		return "team"
	}
}

// eventsToLayeredSources converts session events into layer-tagged text
// fragments for the layered summarizer. SharedRecord payloads are rendered as
// "[name] summary"; other events fall back to their type as a lightweight
// signal.
// eventsToLayeredSources tags each event with its layer and, when the event
// carries one, the owner the layer's private scope should name.
//
// The owner comes from the event header rather than being derived from the
// layer word: "agent"/"team" say *what kind* of privacy is claimed, and the
// path that will enforce it needs the name. An event without a TeamID yields
// no owner, and the distilled entry is then downgraded to flow by
// withKnowledgeOwner instead of being written as a private entry that names
// nobody.
func eventsToLayeredSources(events []storage.SessionEvent) []knowledge.LayeredSource {
	var sources []knowledge.LayeredSource
	for _, event := range events {
		layer := eventLayer(event.Type)
		text := eventSourceText(event)
		if text == "" {
			continue
		}
		sources = append(sources, knowledge.LayeredSource{
			Layer: layer,
			Text:  text,
			Owner: eventOwner(event, layer),
		})
	}
	return sources
}

// eventOwner extracts the owner name a layer's private entries should carry.
// Only the team id is available on the event header; the agent identity lives
// in the session's call context, which the header does not reproduce, so an
// agent-layer source yields no owner and its entry falls back to flow rather
// than being attributed to a guessed agent.
func eventOwner(event storage.SessionEvent, layer string) string {
	if layer != "team" {
		return ""
	}
	return strings.TrimSpace(event.TeamID)
}

// eventSourceText renders a single session event as a text fragment suitable
// for distillation. SharedRecord payloads carry their name/summary; other
// events contribute their type plus a compact JSON payload when non-empty.
func eventSourceText(event storage.SessionEvent) string {
	if event.Type == types.EventSharedRecordPublished {
		raw, ok := event.Payload["record"]
		if !ok {
			return ""
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return ""
		}
		var record types.SharedRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return ""
		}
		name := strings.TrimSpace(record.Name)
		summary := strings.TrimSpace(record.Summary)
		switch {
		case name == "" && summary == "":
			return ""
		case name == "":
			return summary
		case summary == "":
			return name
		default:
			return fmt.Sprintf("[%s] %s", name, summary)
		}
	}

	// Non-shared-record events: use the type and, when present, a compact
	// payload so the summarizer can see the substantive content.
	if len(event.Payload) == 0 {
		return event.Type
	}
	data, err := json.Marshal(event.Payload)
	if err != nil {
		return event.Type
	}
	return fmt.Sprintf("%s %s", event.Type, string(data))
}

// parseKnowledgeMarkdown converts the summarizer's markdown output into a
// KnowledgeEntry, extracting the stable id/scope/confidence/keywords from the
// frontmatter and the title/body from the document.
func parseKnowledgeMarkdown(md, sessionID, scope string) (types.KnowledgeEntry, error) {
	var meta struct {
		ID         string   `yaml:"id"`
		Scope      string   `yaml:"scope"`
		Confidence string   `yaml:"confidence"`
		Keywords   []string `yaml:"keywords"`
		Status     string   `yaml:"status"`
	}
	body, err := frontmatter.Parse(strings.NewReader(md), &meta)
	if err != nil {
		return types.KnowledgeEntry{}, fmt.Errorf("parse knowledge markdown: %w", err)
	}
	content := strings.TrimSpace(string(body))
	if content == "" {
		return types.KnowledgeEntry{}, fmt.Errorf("knowledge summarizer returned empty body")
	}

	id := strings.TrimSpace(meta.ID)
	if id == "" {
		id = sessionID
	}

	title := firstLineOf(content)
	if strings.HasPrefix(title, "#") {
		title = strings.TrimSpace(strings.TrimLeft(title, "#"))
	}

	scopeType := strings.ToLower(scope)
	if scopeType == "" {
		scopeType = strings.ToLower(meta.Scope)
	}
	scopeType = normalizeScope(scopeType)

	entry := types.KnowledgeEntry{
		ID:         id,
		Title:      title,
		Content:    content,
		Keys:       meta.Keywords,
		Scope:      types.Scope{Type: scopeType},
		Status:     "active",
		Confidence: meta.Confidence,
		Source:     sessionID,
		Basis:      []types.BasisRef{{Kind: "session", Path: sessionID}},
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	return entry, nil
}

// runKnowledgeCLI dispatches `heron knowledge <sid|gc>`. With no argument it
// learns every session; with `gc` it archives stale knowledge; otherwise the
// argument is treated as a session id to learn incrementally.
func runKnowledgeCLI(args []string) {
	if len(args) == 0 {
		flowPath := resolveFlowPath("")
		if flowPath == "" {
			fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required")
			fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
			os.Exit(1)
		}
		if err := learnAllSessions(flowPath, ""); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	switch args[0] {
	case "gc":
		runKnowledgeGCCLI(args[1:])
	default:
		runLearnCLI(args)
	}
}

// normalizeScope maps a scope string onto the canonical flow|team|agent set.
// Legacy values ("all" -> flow, "agents" -> agent) are tolerated so old
// frontmatter keeps loading correctly.
//
// This only chooses the *spelling* of the scope. It does not decide who owns a
// private entry, because a bare "agent"/"team" names nobody — and an entry that
// claims privacy without naming an owner is now rejected at load rather than
// silently indexed and reachable by no one. The caller pairs this with an owner
// (withKnowledgeOwner) before writing, so what lands on disk is a scope a path
// can enforce.
func normalizeScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "team", "agent":
		return strings.ToLower(strings.TrimSpace(scope))
	case "all":
		return "flow"
	case "agents":
		return "agent"
	default:
		return "flow"
	}
}

// withKnowledgeOwner fills in the owner list a private scope requires, or
// downgrades the scope to flow when no owner is known.
//
// The learn path distills a session into knowledge and its summarizer emits a
// scope word ("agent", "team", "flow") with no owner attached — the owner is a
// property of *where the rule came from*, which is the session's agent and
// team, not something the model can be expected to invent. Without this the
// entry would be written with scope.type: agent and an empty scope.agents,
// which the loader rejects (private to nobody is unreachable), so every
// distilled agent-scoped rule would turn into a startup failure.
//
// Downgrading to flow when there is no owner is the honest fallback: the
// entry's text is still useful, and "visible to everyone" is a claim the layout
// can enforce, whereas a private scope naming nobody is not.
func withKnowledgeOwner(entry types.KnowledgeEntry, agentID, teamID string) types.KnowledgeEntry {
	switch entry.Scope.Type {
	case "agent":
		entry.Scope.Agents = nonEmptyStrings(append(entry.Scope.Agents, agentID))
		if len(entry.Scope.Agents) == 0 {
			entry.Scope = types.Scope{Type: "flow"}
		}
	case "team":
		entry.Scope.Teams = nonEmptyStrings(append(entry.Scope.Teams, teamID))
		if len(entry.Scope.Teams) == 0 {
			entry.Scope = types.Scope{Type: "flow"}
		}
	}
	return entry
}

// nonEmptyStrings drops blank entries so appending an unknown owner cannot
// produce a list that is non-empty but names nobody.
func nonEmptyStrings(values []string) []string {
	var result []string
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// sourceOwners collects the first owner named per layer, which is the value a
// distilled entry of that layer should be attributed to. Layers with no owner
// are absent from the result, not present with an empty string, so callers can
// tell "unknown" from "known to be empty".
func sourceOwners(sources []knowledge.LayeredSource) map[string]string {
	owners := make(map[string]string)
	for _, src := range sources {
		layer := strings.TrimSpace(src.Layer)
		owner := strings.TrimSpace(src.Owner)
		if layer == "" || owner == "" {
			continue
		}
		if _, seen := owners[layer]; !seen {
			owners[layer] = owner
		}
	}
	return owners
}

func knowledgeStore() *knowledge.MarkdownStore {
	files := storage.NewFileStore(".")
	root := filepath.Join(".agents", "knowledge")
	return knowledge.NewMarkdownStore(files, root)
}

// runKnowledgeGCCLI archives stale knowledge.
//
// # What GC can and cannot still decide
//
// It used to archive on two signals: an explicit ExpiresAt, and "older than the
// window AND never hit". The second is gone. Hits were recorded by the
// knowledge injector as it matched entries per query; with retrieval moved to
// agentic search there is no injector to observe a hit, and nothing else in the
// engine sees the model read a knowledge file — Grep and Read are generic tools
// with no idea that a path happens to be knowledge. Rather than keep consulting
// a stats file that would be empty forever (and so silently archive every entry
// old enough to qualify, reporting "zero hits" as if it were a fact), GC now
// decides on ExpiresAt alone.
//
// The consequence is deliberate and worth stating plainly: age by itself no
// longer archives anything. An entry with no ExpiresAt is kept indefinitely.
// That is the conservative direction — the alternative is deleting knowledge
// the model may be relying on, on the strength of a signal that stopped being
// collected.
func runKnowledgeGCCLI(args []string) {
	fs := flag.NewFlagSet("knowledge gc", flag.ExitOnError)
	_ = fs.Parse(args)

	store := knowledgeStore()
	entries, err := store.LoadAll(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	now := time.Now().UTC()

	archived := 0
	for _, e := range entries {
		if e.Status != "active" {
			continue
		}
		if shouldArchive(e, now) {
			if err := store.Archive(context.Background(), e.ID); err != nil {
				fmt.Fprintf(os.Stderr, "Error archiving %q: %v\n", e.ID, err)
				os.Exit(1)
			}
			fmt.Printf("Archived %q\n", e.ID)
			archived++
		}
	}
	fmt.Printf("GC complete: %d knowledge archived.\n", archived)
}

// shouldArchive decides whether an active entry should be archived during GC.
//
// Only an explicit ExpiresAt is consulted; see runKnowledgeGCCLI for why the
// "stale by age and never used" rule was removed rather than left reading an
// empty stats file.
func shouldArchive(e types.KnowledgeEntry, now time.Time) bool {
	if e.ExpiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, e.ExpiresAt)
	if err != nil {
		// An unparsable ExpiresAt is treated as "no expiry" rather than as an
		// immediate one: a typo in a timestamp must not delete the entry.
		return false
	}
	return now.After(t)
}

func firstLineOf(content string) string {
	if index := strings.IndexByte(content, '\n'); index >= 0 {
		return strings.TrimSpace(content[:index])
	}
	return strings.TrimSpace(content)
}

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

	runner := &sessionFlowRunner{runtime: bundle.Flow, sessionID: sessionID}
	model := view.NewTUIModel(
		bundle.Definitions.Flow.ID,
		modelName,
		len(bundle.Definitions.Agents),
		len(bundle.Definitions.Flow.Teams),
		runner,
	)
	model.SetTeams(flowTeamNames(bundle.Definitions))
	model.SetSessionID(sessionID)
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
	// Mouse tracking is enabled so the wheel scrolls the transcript. That also
	// hands drag events to us instead of the terminal, so native drag-select is
	// off by default — the standard TUI trade-off (opencode, Claude Code, Gemini
	// CLI all do this). The escape hatch is Shift+drag (Option on some
	// terminals).
	if _, err := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run(); err != nil {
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

// runList implements `heron --list`.
//
// Behaviour splits on whether the terminal is interactive:
//   - stdout AND stdin are a tty: show a full-screen picker and, on selection,
//     resume that session in the TUI.
//   - otherwise (a pipe, redirect, or CI): print a plain-text list so
//     `heron --list | grep …` works and never blocks on a full-screen UI.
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
	_, _ = fmt.Fprintln(out, "Options:")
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

type sessionFlowRunner struct {
	runtime   types.FlowRuntime
	sessionID string
}

func (r *sessionFlowRunner) Run(ctx context.Context, input string) (*view.FlowResult, error) {
	var (
		result types.FlowTurnResult
		err    error
	)
	if r.sessionID == "" {
		result, err = r.runtime.Start(ctx, types.StartFlowRequest{Input: input})
	} else {
		result, err = r.runtime.HandleInput(ctx, r.sessionID, input)
	}
	if err != nil {
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.projectTurn(result)
}

// RunTarget starts the turn at a named Team. A targeted message needs a session
// to be aimed inside, so an empty one is created first; Start has no way to say
// where the turn should begin.
func (r *sessionFlowRunner) RunTarget(ctx context.Context, target, input string) (*view.FlowResult, error) {
	targeted, ok := r.runtime.(types.TargetedFlowRuntime)
	if !ok {
		return nil, fmt.Errorf("this runtime cannot start a turn at team %q", target)
	}
	if r.sessionID == "" {
		creator, ok := r.runtime.(types.SessionCreator)
		if !ok {
			return nil, fmt.Errorf("this runtime cannot open a session for team %q", target)
		}
		session, err := creator.CreateSession(ctx, "")
		if err != nil {
			return nil, err
		}
		r.sessionID = session.ID
	}
	result, err := targeted.HandleUserInput(ctx, r.sessionID, types.UserInput{Text: input, Team: target})
	if err != nil {
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.projectTurn(result)
}

// flowTeamNames lists the Flow's bindings in a stable order so the terminal can
// offer them and reject a name before a turn starts.
func flowTeamNames(defs *types.Definitions) []string {
	if defs == nil {
		return nil
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name, binding := range defs.Flow.Teams {
		// The terminal has no way to hand an isolated Team a task_key yet, and
		// offering the name anyway leads to a refusal the reader cannot act on.
		if binding.EffectiveLifecycle().IsIsolated() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// projectTurn maps a FlowTurnResult onto the view's display model, shared by
// Run and Recover.
func (r *sessionFlowRunner) projectTurn(result types.FlowTurnResult) (*view.FlowResult, error) {
	outputs := make([]view.TeamOutput, 0, len(result.TeamResults))
	for _, teamResult := range result.TeamResults {
		outputs = append(outputs, view.TeamOutput{
			TeamID:   teamResult.Turn.TeamID,
			Reply:    teamResult.Reply,
			Records:  teamResult.Records,
			Duration: teamTurnDuration(teamResult.Turn),
			Calls:    callOutputs(teamResult),
		})
	}
	return &view.FlowResult{
		Teams:            outputs,
		Status:           result.Session.Status,
		Usage:            aggregateTeamUsage(result.TeamResults),
		SessionID:        result.Session.ID,
		PendingApprovals: result.PendingApprovals,
	}, nil
}

// teamTurnDuration returns how long a TeamTurn took, or 0 if it has not
// finished (FinishedAt is a pointer so a running turn is distinguishable).
func teamTurnDuration(turn types.TeamTurn) time.Duration {
	if turn.FinishedAt == nil {
		return 0
	}
	return turn.FinishedAt.Sub(turn.StartedAt)
}

// callOutputs projects a TeamTurn's calls into display order: sorted by call
// name. CallResults is a map, so without an explicit order the UI would shuffle
// between runs; the call name is the map key and is stable across replay.
func callOutputs(teamResult types.TeamTurnResult) []view.CallOutput {
	if len(teamResult.CallResults) == 0 {
		return nil
	}
	names := make([]string, 0, len(teamResult.CallResults))
	for name := range teamResult.CallResults {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]view.CallOutput, 0, len(names))
	for _, name := range names {
		call := teamResult.CallResults[name]
		reply := strings.TrimSpace(call.Reply)
		// A call with nothing to show (no reply and no operations) would render
		// an empty header, so drop it.
		if reply == "" && len(call.WorkspaceOps) == 0 {
			continue
		}
		out = append(out, view.CallOutput{
			CallID:  name,
			AgentID: call.AgentID,
			Reply:   call.Reply,
			Ops:     opOutputs(call.WorkspaceOps),
		})
	}
	return out
}

// opOutputs projects workspace operations into one-line display entries.
func opOutputs(ops []types.WorkspaceOperation) []view.OpOutput {
	if len(ops) == 0 {
		return nil
	}
	out := make([]view.OpOutput, 0, len(ops))
	for _, op := range ops {
		subject := strings.TrimSpace(op.Command)
		if subject == "" {
			subject = strings.TrimSpace(op.Path)
		}
		if subject == "" {
			subject = strings.TrimSpace(op.Summary)
		}
		out = append(out, view.OpOutput{
			Kind:     op.Kind,
			Subject:  subject,
			ExitCode: op.ExitCode,
			Failed:   op.ExitCode != 0,
		})
	}
	return out
}

func aggregateTeamUsage(results []types.TeamTurnResult) types.TokenUsage {
	var usage types.TokenUsage
	for _, result := range results {
		usage.PromptTokens += result.Usage.PromptTokens
		usage.CompletionTokens += result.Usage.CompletionTokens
		usage.ReasoningTokens += result.Usage.ReasoningTokens
		usage.TotalTokens += result.Usage.TotalTokens
		usage.PromptCacheHitTokens += result.Usage.PromptCacheHitTokens
		usage.PromptCacheMissTokens += result.Usage.PromptCacheMissTokens
		usage.CacheReadInputTokens += result.Usage.CacheReadInputTokens
		usage.CacheCreationInputTokens += result.Usage.CacheCreationInputTokens
	}
	return usage
}

// cliOverrides carries command-line overrides for settings that normally come
// from .agents/settings.json or .agents/models.json.
type cliOverrides struct {
	model     string
	logLevel  string
	maxRounds int
}

func buildCurrentRuntime(ctx context.Context, flowPath string, o cliOverrides, options ...app.BuildOption) (*app.RuntimeBundle, string, error) {
	var resolved ModelsConfig
	definitions, provider, err := buildProvider(ctx, flowPath, o.model, &resolved)
	if err != nil {
		return nil, "", err
	}
	applyMaxRounds(&definitions.Limits, o.maxRounds)
	// The store freezes the absolute config root and flow path so a later
	// reload re-reads the same files regardless of cwd. Everything the runtime
	// does today is cwd-relative; resolving here, once, is what makes the
	// reload path independent of the process's working directory.
	absFlow, err := filepath.Abs(flowPath)
	if err != nil {
		return nil, "", fmt.Errorf("resolve flow path %q: %w", flowPath, err)
	}
	store := types.NewDefinitionStore(definitions, config.ConfigRootForFlow(absFlow), absFlow)
	options = append(options, app.WithCapabilityModels(resolved.Capabilities))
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
func printBuiltinSkillWarnings(defs *types.Definitions) {
	missing := config.BuiltinAgentsMissingSkills(defs)
	names := make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("warning: builtin agent %q declares skill(s) %s that this workspace does not provide; install them under .agents/skills (a symlink is fine)\n",
			name, strings.Join(missing[name], ", "))
	}
}

func checkConfigOnly(flowPath string) int {
	loader := config.NewConfigLoader(".")
	defs, err := loader.LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: resolveFlowPath(flowPath),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	isolated := 0
	for _, name := range names {
		binding := defs.Flow.Teams[name]
		lifecycle := binding.EffectiveLifecycle()
		if lifecycle.IsIsolated() {
			isolated++
		}
		origin := ""
		if binding.Builtin {
			// Say where a binding came from: a Team nobody declared in this
			// workspace would otherwise look like a typo in the flow file.
			origin = "  (builtin)"
		}
		fmt.Printf("%-12s team=%-12s lifecycle=%s%s\n", name, binding.TeamID, lifecycle, origin)
	}
	fmt.Printf("flow %s: %d bindings ok (%d isolated)\n", defs.Flow.ID, len(names), isolated)
	printConditionalRules(defs)
	printAgentOverrides()
	printToolSurfaceWarnings(defs)
	printPrivateKnowledgeBashWarnings(defs)
	printBuiltinSkillWarnings(defs)
	printUnknownSettingsWarnings()
	printDispatchRecordWarnings(defs)
	// The permission posture is validated here: this mode exists to refuse a
	// deployment that would behave differently than its author thinks, and a
	// misspelled decision silently falling back to allow is exactly that.
	if problems := loader.LoadPermissions().Validate(); len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintf(os.Stderr, "config invalid: %s\n", problem)
		}
		return 1
	}
	return modelPoolCheck()
}

// printImageTool reports whether the Image tool will be registered.
//
// It is a one-line answer to "why can't the model generate images": the section
// can be on while the catalog offered no image model, and that difference is
// otherwise only visible as an absent tool.
func printImageTool(image types.ImageToolConfig, capabilities []types.CapabilityModel) {
	if !image.Enabled {
		return
	}
	chosen := ""
	for _, capability := range capabilities {
		if capability.Type != "image" || capability.BaseURL == "" {
			continue
		}
		if image.Model == "" || capability.Name == image.Model {
			chosen = capability.Name
			break
		}
	}
	if chosen == "" {
		fmt.Printf("image tool: disabled (tools.image is on but the catalog listed no image model)\n")
		return
	}
	fmt.Printf("image tool: enabled (model %s)\n", chosen)
}

// printJudgeTool reports whether the Judge tool will be registered.
func printJudgeTool(judge types.JudgeToolConfig, capabilities []types.CapabilityModel) {
	if !judge.Enabled {
		return
	}
	chosen := ""
	for _, capability := range capabilities {
		if capability.Type != "decision" || capability.BaseURL == "" {
			continue
		}
		if judge.Model == "" || capability.Name == judge.Model {
			chosen = capability.Name
			break
		}
	}
	if chosen == "" {
		fmt.Printf("judge tool: disabled (tools.judge is on but the catalog listed no decision model)\n")
		return
	}
	fmt.Printf("judge tool: enabled (model %s)\n", chosen)
}

// printSpeechTool reports whether the Speech tool will be registered.
func printSpeechTool(speech types.SpeechToolConfig) {
	if !speech.Enabled {
		return
	}
	if strings.TrimSpace(speech.BaseURL) == "" {
		fmt.Printf("speech tool: disabled (tools.speech is on but base_url is empty)\n")
		return
	}
	if strings.TrimSpace(speech.Model) == "" {
		fmt.Printf("speech tool: disabled (tools.speech is on but model is empty)\n")
		return
	}
	fmt.Printf("speech tool: enabled (provider %s, model %s, voice %s)\n",
		speech.Provider, speech.Model, speech.Voice)
	// Two fields have no counterpart in the other shape. Silently dropping them
	// is how "I set a speed and nothing changed" becomes a bug report.
	if speech.Provider == "elevenlabs" && (speech.Speed > 0 || strings.TrimSpace(speech.Instructions) != "") {
		fmt.Printf("speech tool: note - speed/instructions have no elevenlabs equivalent and are ignored\n")
	}
}

// printAgentOverrides reports the settings.json agent overrides in effect.
//
// An override wins over the AGENT.md without editing it, which is the point —
// and also the reason it has to be printed: otherwise "why is this agent
// running that model" has no answer short of diffing settings against every
// definition on disk.
func printAgentOverrides() {
	overrides, err := config.NewConfigLoader(".").LoadAgentOverrides()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		return
	}
	if len(overrides) == 0 {
		return
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sections := make([]string, 0, 4)
		var patch map[string]any
		if err := json.Unmarshal(overrides[name], &patch); err == nil {
			for key := range patch {
				sections = append(sections, key)
			}
			sort.Strings(sections)
		}
		fmt.Printf("agent %-16s overridden by settings.json agents.%s (%s)\n",
			name, name, strings.Join(sections, ", "))
	}
}

// modelPoolCheck reports what .agents/models.json resolves to, including the
// catalogs discovery fetched or served from cache.
//
// It resolves models without building a provider: --check-config answers "is
// this configuration valid", and constructing a provider would also pin the
// HTTP and streaming decisions that belong to a real run.
//
// A project without models.json is warned about rather than rejected — this mode
// has always validated orchestration definitions, and a registry is not a
// prerequisite for checking them. A models.json that exists but does not resolve
// is an error: that is the case a person runs this command to catch.
func modelPoolCheck() int {
	if _, err := os.Stat(filepath.Join(".agents", "models.json")); err != nil {
		fmt.Fprintln(os.Stderr, "warning: .agents/models.json not found; model pool not checked")
		return 0
	}
	models, reports, err := resolveModels(context.Background(), "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}
	defaultName := models.Model
	if profile, err := resolveModelProfile(models); err == nil {
		defaultName = profile.Name
	}
	checkLoader := config.NewConfigLoader(".")
	printImageTool(checkLoader.LoadImageToolSettings(), models.Capabilities)
	printJudgeTool(checkLoader.LoadJudgeToolSettings(), models.Capabilities)
	printSpeechTool(checkLoader.LoadSpeechToolSettings())

	discoveryUsed := false
	for _, report := range reports {
		fmt.Printf("%-12s models: %s\n", report.Provider, report.Summary())
		if report.Source != "disabled" {
			discoveryUsed = true
		}
	}
	source := "static"
	if discoveryUsed {
		source = "static+discovery"
	}
	fmt.Printf("model pool: %d profiles (%s), default %s\n", len(models.Models), source, defaultName)
	return 0
}

// printUnknownSettingsWarnings reports keys in .agents/settings.json that no
// loader reads.
//
// A misspelled key is silent at runtime — each loader decodes its own section
// and ignores the rest — so the file looks applied while part of it does
// nothing. Printing here as well as through the logger is deliberate:
// --check-config is the command a person runs *to* validate configuration, and
// it never builds a logger.
func printUnknownSettingsWarnings() {
	for _, unknown := range config.NewConfigLoader(".").UnknownSettingsFields() {
		fmt.Fprintf(os.Stderr, "warning: .agents/settings.json: %s\n", unknown)
	}
}

// handleMetrics serves the process counters in Prometheus text exposition
// format.
//
// The counters are a handful of integers, so the exposition is written here
// rather than through a client library: one format string instead of a
// dependency, and a scraper either parses it or the bug is in this function.
func handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, metrics.Render())
}

// printConditionalRules lists the rules that are not in the system prompt, and
// reports the path patterns that can never match.
//
// A conditional rule is invisible by design: it is absent from the prompt on
// every turn that does not touch its directory. That is the point, and it is
// also why it needs printing — "why did this rule never apply" has no answer
// anywhere else. The lint half matters as much: an absolute pattern or a ".."
// silently never matches.
func printConditionalRules(defs *types.Definitions) {
	if defs == nil {
		return
	}
	names := make([]string, 0, len(defs.Rules))
	for name := range defs.Rules {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rule := defs.Rules[name]
		if len(rule.Paths) == 0 {
			continue
		}
		fmt.Fprintf(os.Stderr, "info: rule %q is conditional: paths=%v\n", rule.ID, rule.Paths)
		if warning := config.RulePathConfigWarning(rule); warning != "" {
			fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
		}
	}
}

// printToolSurfaceWarnings reports tool declarations the derived surface makes
// redundant, so a definition that looks like it injects Bash does not silently mean
// something else. Warnings, not errors: the runtime resolves them the same way.
func printToolSurfaceWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, warning := range config.ToolSurfaceWarnings(defs.Agents[name]) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
		}
	}
	for _, warning := range config.REPLDisabledWarnings(defs) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	for _, warning := range config.HITLScriptWarnings(defs) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

// printDispatchRecordWarnings names dispatch edges whose command call can only
// resolve the caller's own output record after that caller's turn ends. The
// dispatch waits for that boundary, so the wait is expected behaviour rather
// than a stall.
func printDispatchRecordWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	for _, warning := range config.DispatchRecordWarnings(defs.Flow, defs.Teams) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

// printPrivateKnowledgeBashWarnings reports Agents whose private knowledge tree
// makes the tool gate withhold Bash at run time.
//
// The tree is read here because the definition alone cannot answer it: a
// directory that is missing, empty, or holds only index.md protects nothing and
// costs the Agent no tool. An unreadable tree is reported separately rather than
// skipped — the gate treats it as private and withholds Bash, so staying quiet
// would call the definition fine and let it fail on its first shell call.
func printPrivateKnowledgeBashWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	files := storage.NewFileStore(".")
	ctx := context.Background()
	hasPrivate := make(map[string]bool, len(defs.Agents))
	for name := range defs.Agents {
		has, err := knowledge.HasPrivateEntries(ctx, files, name)
		if err != nil {
			fmt.Fprintf(os.Stderr,
				"warning: agent %q: private knowledge tree could not be read (%v); Bash is withheld at run time rather than granted unread\n",
				name, err)
			continue
		}
		if has {
			hasPrivate[name] = true
		}
	}
	for _, warning := range config.PrivateKnowledgeBashWarnings(defs, hasPrivate) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

func applyMaxRounds(limits *types.RuntimeLimits, maxRounds int) {
	if limits == nil || maxRounds <= 0 {
		return
	}
	limits.MaxAgentRounds = maxRounds
}

// buildProvider loads flow definitions and constructs the model provider
// router. It is shared by the interactive/HTTP runtimes and the summary CLI so
// provider construction stays in one place. modelOverride, when non-empty,
// replaces the default model selected by models.json's "model" field.
//
// The startup loader stays cwd-relative on purpose. Its base also feeds the
// legacy settings reads (models.json, settings.json, logging) that have always
// resolved against the process cwd, so switching it to an absolute base would
// silently change which files the engine starts from. The reload path, built
// separately in BuildRuntime, is the one that needs an absolute root.
// buildProvider builds the definition tree and the model router.
//
// capture, when given, receives the resolved model configuration including the
// catalog snapshots. It is an out-parameter rather than a fourth return value
// because every other caller (single-prompt runs, --check-config, tests) has no
// use for it and would only carry a blank identifier for it.
func buildProvider(ctx context.Context, flowPath, modelOverride string, capture ...*ModelsConfig) (*types.Definitions, *model.ProviderRouter, error) {
	loader := config.NewConfigLoader(".")
	definitions, err := loader.LoadDefinitions(ctx, config.DefinitionsLoadRequest{
		FlowPath: flowPath,
	})
	if err != nil {
		return nil, nil, err
	}
	printConditionalRules(definitions)

	models, _, err := resolveModels(ctx, modelOverride)
	if err != nil {
		return nil, nil, err
	}
	if len(capture) > 0 && capture[0] != nil {
		*capture[0] = *models
	}
	defaultProfile, err := resolveModelProfile(models)
	if err != nil {
		return nil, nil, err
	}
	if defaultProfile.APIKey == "" {
		return nil, nil, fmt.Errorf("API key for default model %q is not set", defaultProfile.Name)
	}

	provider, err := model.NewProviderRouter(models.Model, models.Models)
	if err != nil {
		return nil, nil, fmt.Errorf("build model providers: %w", err)
	}
	return definitions, provider, nil
}

type ModelsConfig struct {
	Model string `json:"model"`
	// DefaultMaxOutputTokens overrides the engine-wide cap a model call carries
	// when neither the Agent nor the model profile sets one. Absent keeps the
	// built-in default.
	DefaultMaxOutputTokens int `json:"default_max_output_tokens,omitempty"`
	// DefaultReasoningEffort overrides the effort a reasoning model uses when
	// neither the Agent nor the model profile names one. Absent keeps the
	// built-in default.
	DefaultReasoningEffort string `json:"default_reasoning_effort,omitempty"`
	// Providers declares the connection settings shared by models that name it
	// through provider_ref, and optionally the catalog to discover models from.
	Providers []types.ProviderTemplate `json:"providers,omitempty"`
	Models    []types.ModelProfile     `json:"models"`
	// Discovery is what each provider's catalog returned. It is resolved, not
	// read: no file may set it, which is why it has no JSON name.
	Discovery []types.DiscoverySnapshot `json:"-"`
	// Origins says where each registered model came from: written in models[],
	// discovered from a catalog, or both. Without it a model picker cannot show
	// that two entries with the same shape arrived by different routes.
	Origins map[string]string `json:"-"`
	// Capabilities are the non-chat models a tool can call. They are kept apart
	// from Models because a video or embedding model registered as a chat profile
	// would fail on its first turn.
	Capabilities []types.CapabilityModel `json:"-"`
}

// discoveryCachePath is where a fetched catalog is kept between starts. It sits
// under .agents/data/ because that tree is already the runtime's scratch space
// and is gitignored.
var discoveryCachePath = filepath.Join(".agents", "data", "models-cache.json")

func loadModelsConfig() (*ModelsConfig, error) {
	data, err := os.ReadFile(filepath.Join(".agents", "models.json"))
	if err != nil {
		return nil, err
	}
	var config ModelsConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	model.SetDefaultMaxOutputTokens(config.DefaultMaxOutputTokens)
	model.SetDefaultReasoningEffort(config.DefaultReasoningEffort)
	return &config, nil
}

// resolveModels turns .agents/models.json into the flat profile list the router
// needs: templates expanded, catalogs discovered, both sources merged.
//
// Discovery runs for every provider that enables it, in parallel, before the
// merge. Serially would pay one timeout per provider on start-up, so three
// unreachable providers would delay every command by fifteen seconds.
//
// The returned reports describe what each provider contributed, including the
// failures that were survived; callers print them rather than logging twice.
func resolveModels(ctx context.Context, modelOverride string) (*ModelsConfig, []model.DiscoveryReport, error) {
	models, err := loadModelsConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("load .agents/models.json: %w", err)
	}

	// Template keys are resolved before discovery because the catalog request
	// authenticates with them. The resolved value is kept in a copy: profiles
	// inherit the template's original spelling, so a `${VAR}` that is not set
	// stays "not set" instead of silently borrowing OPENAI_API_KEY from the
	// environment and sending it to whatever host the template points at.
	discoveryProviders := make([]types.ProviderTemplate, len(models.Providers))
	copy(discoveryProviders, models.Providers)
	for i := range discoveryProviders {
		discoveryProviders[i].APIKey = resolveAPIKey(discoveryProviders[i].APIKey, envAPIKeyForProtocol(discoveryProviders[i].Protocol))
	}

	staticProfiles, err := model.ApplyProviderTemplates(models.Models, models.Providers)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve providers[]: %w", err)
	}
	// Static keys resolve exactly once, after inheritance, so an inherited
	// `${VAR}` is expanded while a profile that declares no key at all still
	// gets the provider-scoped environment fallback it always had.
	for i := range staticProfiles {
		staticProfiles[i].APIKey = resolveAPIKey(staticProfiles[i].APIKey, apiKeyFallbackFor(staticProfiles[i]))
	}

	discoverer := &model.Discoverer{
		Cache:    model.OpenDiscoveryCache(discoveryCachePath),
		Disabled: discoveryDisabled(),
	}
	discovered, reports, snapshots := discoverCatalogs(ctx, discoverer, discoveryProviders)

	// Discovered profiles already carry the resolved template key, so they are
	// not resolved again: a second pass would turn "template key missing" into
	// "fall back to another provider's key".
	merged, _ := model.MergeProfiles(staticProfiles, discovered)
	// Discovered profiles are built from the catalog alone, so the template's
	// headers are merged into them here: a header the whole provider needs — a
	// routing-session id, a tenant id — has to reach the models it discovered,
	// not only the ones declared in models[].
	merged = model.ApplyProviderHeaders(merged, models.Providers)
	if err := enforceDiscoveryPolicy(models.Providers, reports); err != nil {
		return nil, reports, err
	}
	if len(merged) == 0 {
		return nil, reports, fmt.Errorf("models.json has no models: no models[] entries and none discovered (%s)", describeDiscovery(reports))
	}

	models.Models = merged
	models.Discovery = snapshots
	models.Origins = modelOrigins(staticProfiles, discovered)
	models.Capabilities = buildCapabilities(discoveryProviders, snapshots)
	if strings.TrimSpace(modelOverride) != "" {
		models.Model = modelOverride
	}
	return models, reports, nil
}

// discoverCatalogs runs every enabled provider's discovery concurrently and
// returns the discovered profiles in provider order.
//
// Provider order is part of the result: two providers that serve the same model
// id produce two distinct names only when name_prefix is set, and the later one
// must lose predictably rather than by goroutine scheduling.
func discoverCatalogs(ctx context.Context, discoverer *model.Discoverer, providers []types.ProviderTemplate) ([]types.ModelProfile, []model.DiscoveryReport, []types.DiscoverySnapshot) {
	results := make([]model.DiscoveryResult, len(providers))
	var wg sync.WaitGroup
	for i, template := range providers {
		wg.Add(1)
		go func(index int, template types.ProviderTemplate) {
			defer wg.Done()
			results[index] = discoverer.Discover(ctx, template)
		}(i, template)
	}
	wg.Wait()

	profiles := make([]types.ModelProfile, 0, len(providers))
	reports := make([]model.DiscoveryReport, 0, len(providers))
	snapshots := make([]types.DiscoverySnapshot, 0, len(providers))
	seen := make(map[string]int, len(providers))
	for _, result := range results {
		if result.Provider == "" && len(result.Models) == 0 {
			continue
		}
		reports = append(reports, result.Report)
		snapshots = append(snapshots, discoverySnapshot(result))
		for _, profile := range result.Models {
			seen[profile.Name]++
			if seen[profile.Name] > 1 {
				// Duplicate names across providers are a configuration conflict:
				// the router indexes by name, so only the first can win.
				report := result.Report
				report.Err = fmt.Errorf("model %q is served by more than one provider; only the first wins (set discovery.name_prefix to keep both)", profile.Name)
				reports[len(reports)-1] = report
				continue
			}
			profiles = append(profiles, profile)
		}
	}
	return profiles, reports, snapshots
}

// buildCapabilities turns non-chat catalog entries into something a tool can
// call: a name, the surface it lives on, the endpoint, and the provider key.
func buildCapabilities(providers []types.ProviderTemplate, snapshots []types.DiscoverySnapshot) []types.CapabilityModel {
	keys := make(map[string]string, len(providers))
	for _, provider := range providers {
		keys[provider.Name] = provider.APIKey
	}

	var out []types.CapabilityModel
	for _, snapshot := range snapshots {
		key := keys[snapshot.Provider]
		for _, entry := range snapshot.Catalog {
			if entry.Type == "" || entry.Type == "chat" {
				continue
			}
			// Without a family endpoint there is nothing to call: the provider
			// listed the model but not the surface that serves it.
			if entry.APIFamily == "" || entry.FamilyBaseURL == "" {
				continue
			}
			out = append(out, types.CapabilityModel{
				Name:      entry.ID,
				Type:      entry.Type,
				APIFamily: entry.APIFamily,
				BaseURL:   entry.FamilyBaseURL,
				APIKey:    key,
			})
		}
	}
	return out
}

// modelOrigins labels each registered model by how it got into the registry.
func modelOrigins(staticProfiles, discovered []types.ModelProfile) map[string]string {
	origins := make(map[string]string, len(staticProfiles)+len(discovered))
	for _, profile := range staticProfiles {
		origins[profile.Name] = "static"
	}
	for _, profile := range discovered {
		if origins[profile.Name] == "static" {
			origins[profile.Name] = "static+discovery"
			continue
		}
		origins[profile.Name] = "discovery"
	}
	return origins
}

// discoverySnapshot flattens one provider's result into the shape the page
// renders: the counts, the reasons entries were dropped, and the catalog itself.
func discoverySnapshot(result model.DiscoveryResult) types.DiscoverySnapshot {
	snapshot := types.DiscoverySnapshot{
		Provider:  result.Provider,
		Source:    result.Report.Source,
		Fetched:   result.Report.Fetched,
		Kept:      result.Report.Kept,
		ElapsedMS: result.Report.Elapsed.Milliseconds(),
		Dropped: map[string]int{
			"no_id":            result.Report.Dropped.NoID,
			"no_context":       result.Report.Dropped.NoContext,
			"include":          result.Report.Dropped.Include,
			"exclude":          result.Report.Dropped.Exclude,
			"tool_call":        result.Report.Dropped.ToolCall,
			"min_input_tokens": result.Report.Dropped.MinTokens,
			"max_models":       result.Report.Dropped.Truncated,
			"unsupported_type": result.Report.Dropped.UnsupportedType,
			"unsupported_api":  result.Report.Dropped.UnsupportedAPI,
		},
	}
	if result.Report.Err != nil {
		snapshot.Error = result.Report.Err.Error()
	}
	for _, entry := range result.Catalog {
		snapshot.Catalog = append(snapshot.Catalog, types.CatalogModel{
			ID:            entry.ID,
			Type:          entry.Type,
			APIFamily:     entry.APIFamily,
			FamilyBaseURL: entry.FamilyBaseURL,
			ContextTokens: entry.ContextTokens,
			OutputTokens:  entry.OutputTokens,
			ToolCall:      entry.ToolCall,
			Cost:          entry.Cost,
		})
	}
	return snapshot
}

// enforceDiscoveryPolicy turns a catalog failure into a startup error for
// providers configured with on_error: fail.
//
// A stale cache does not count as a failure: the model pool is complete, only
// possibly out of date, and refusing to start on that basis would make a
// transient network blip indistinguishable from a broken configuration.
func enforceDiscoveryPolicy(providers []types.ProviderTemplate, reports []model.DiscoveryReport) error {
	policies := make(map[string]types.ProviderTemplate, len(providers))
	for _, provider := range providers {
		policies[provider.Name] = provider
	}
	for _, report := range reports {
		if report.Err == nil || report.Source != "error" {
			continue
		}
		provider, ok := policies[report.Provider]
		if !ok || provider.Discovery == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(provider.Discovery.OnError), model.DiscoveryOnErrorFail) {
			continue
		}
		return fmt.Errorf("provider %q model discovery failed: %w", report.Provider, report.Err)
	}
	return nil
}

// describeDiscovery condenses the reports into the clause the "no models"
// error needs, so the reason a pool is empty is in the message itself.
func describeDiscovery(reports []model.DiscoveryReport) string {
	if len(reports) == 0 {
		return "no providers[] discovery configured"
	}
	parts := make([]string, 0, len(reports))
	for _, report := range reports {
		detail := report.Provider + " " + report.Source
		if report.Err != nil {
			detail += ": " + report.Err.Error()
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, "; ")
}

// discoveryDisabled reports whether the operator turned catalog discovery off
// for this machine.
//
// The switch exists because the usual reason to disable discovery is the host
// (an air-gapped build, a CI job that must not depend on a third party), which
// no single provider's configuration can express.
func discoveryDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HERON_MODEL_DISCOVERY"))) {
	case "off", "false", "0", "disabled":
		return true
	default:
		return false
	}
}

// envAPIKeyForProtocol maps a template's protocol to the environment variable
// used when the template declares no api_key.
func envAPIKeyForProtocol(protocol string) string {
	return apiKeyFallbackFor(types.ModelProfile{Protocol: protocol})
}

func resolveModelProfile(config *ModelsConfig) (types.ModelProfile, error) {
	if config == nil || len(config.Models) == 0 {
		return types.ModelProfile{}, fmt.Errorf("models.json has no models")
	}
	selected := strings.TrimSpace(config.Model)
	if selected != "" {
		for _, item := range config.Models {
			if item.Name == selected {
				return item, nil
			}
		}
		return types.ModelProfile{}, fmt.Errorf(
			"model %q not found in the model registry: no models[] entry and nothing discovered with that name",
			selected,
		)
	}
	return config.Models[0], nil
}

// apiKeyFallbackFor maps a model profile to the environment variable that
// should be used as its API key fallback when the profile does not declare one.
// The mapping is provider-aware so a key for one provider is never injected
// into a model of another provider (for example OPENAI_API_KEY must not leak
// into an Anthropic model). Unknown or ambiguous providers get no fallback.
func apiKeyFallbackFor(profile types.ModelProfile) string {
	switch profileProtocol(profile) {
	case "anthropic":
		return os.Getenv("ANTHROPIC_API_KEY")
	case "openai":
		return os.Getenv("OPENAI_API_KEY")
	default:
		return ""
	}
}

// profileProtocol classifies a model profile into a canonical protocol name
// using the same rules as the provider router (Protocol first, then Provider,
// defaulting to openai for backwards compatibility).
func profileProtocol(profile types.ModelProfile) string {
	value := strings.ToLower(strings.TrimSpace(profile.Protocol))
	if value == "" {
		value = strings.ToLower(strings.TrimSpace(profile.Provider))
	}

	switch value {
	case "anthropic", "anthropic_messages", "messages":
		return "anthropic"
	case "openai", "openai_chat", "openai-compatible", "openai_compatible", "chat":
		return "openai"
	default:
		// Existing models.json files only have an OpenAI-compatible endpoint.
		// Keep that format as the safe backwards-compatible default.
		return "openai"
	}
}

func resolveAPIKey(configured, fallback string) string {
	if strings.HasPrefix(configured, "${") && strings.HasSuffix(configured, "}") {
		if value := os.Getenv(strings.TrimSuffix(strings.TrimPrefix(configured, "${"), "}")); value != "" {
			return value
		}
		// An explicit environment reference must not silently fall back to a
		// key for another provider (for example ANTHROPIC_API_KEY -> the
		// process's OPENAI_API_KEY).
		return ""
	}
	if configured != "" {
		return configured
	}
	return fallback
}
