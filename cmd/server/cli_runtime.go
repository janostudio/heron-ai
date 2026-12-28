package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/app"
	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
	if o.pprof {
		if _, stopPprof, err := startPprofServer(os.Stdout); err != nil {
			failServe(bootLogger, "pprof-start", map[string]any{}, err)
		} else {
			defer stopPprof()
		}
	}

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
	handler.SetSessionCleaner(bundle.CleanSession)
	if err := storage.PruneSessionTmp(bundle.Files, 7*24*time.Hour, time.Now().UTC()); err != nil {
		bootLogger.Warn("prune session tmp", map[string]any{"error": err.Error()})
	}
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
	handler.SetKnowledgeDigest(bundle.KnowledgeDigest)
	mux := http.NewServeMux()
	// Sessions: GET lists, POST starts a new one. Everything that acts on one
	// session lives under /api/sessions/{id}/ so its scope is in the path.
	mux.HandleFunc("/api/sessions", handler.HandleRun)
	// The compact state poll and the workspace state stream are the ongoing
	// feed a drawn list needs: row state and counters, without resending the
	// whole index on every tick.
	mux.HandleFunc("GET /api/sessions/states", handler.HandleSessionStates)
	mux.HandleFunc("GET /api/sessions/stream", handler.HandleSessionStream)
	mux.HandleFunc("GET /api/sessions/search", handler.HandleSessionSearch)
	mux.HandleFunc("POST /api/sessions/reindex", handler.HandleSessionReindex)
	mux.HandleFunc("PATCH /api/sessions/{id}", handler.HandlePatchSession)
	// A turn: 202 by default, the turn's events arrive on the session stream;
	// ?wait=1 runs the turn in the request and answers with its result.
	mux.HandleFunc("POST /api/sessions/{id}/turns", handler.HandleTurns)
	// Session record: one endpoint for the timeline, the execution tree and the
	// derived counts. Reading history must not touch live turn state, so it
	// serves from the file store rather than through the runtime.
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	// The first screen of a session in one request: the record page, the task
	// rail summary, the topology snapshot and the recovery state. The tree,
	// older pages and the delta stay on their own endpoints.
	mux.HandleFunc("GET /api/sessions/{id}/head", handler.HandleSessionHead)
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
	mux.HandleFunc("GET /api/sessions/{id}/tasks", handler.HandleTaskTree)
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
	// Cron schedules: read state + definitions, preview an expression, create
	// one and update it. The scheduler itself lives in the engine process; this
	// is the HTTP face over the same definition files.
	mux.HandleFunc("GET /api/crons", handler.HandleCronsList)
	mux.HandleFunc("POST /api/crons", handler.HandleCronCreate)
	mux.HandleFunc("POST /api/crons/preview", handler.HandleCronPreview)
	mux.HandleFunc("PATCH /api/crons/{id}", handler.HandleCronUpdate)
	// Knowledge digest: the HTTP face of the Knowledge tool. learn processes
	// one session (or every session when session_id is omitted); gc archives
	// entries whose expires_at has passed.
	mux.HandleFunc("POST /api/knowledge/learn", handler.HandleKnowledgeLearn)
	mux.HandleFunc("POST /api/knowledge/gc", handler.HandleKnowledgeGC)
	mux.HandleFunc("GET /api/knowledge", handler.HandleKnowledgeList)
	mux.HandleFunc("GET /api/knowledge/pages/{id}", handler.HandleKnowledgeRead)
	mux.HandleFunc("GET /api/knowledge/pages/{id}/links", handler.HandleKnowledgePageLinks)
	mux.HandleFunc("GET /api/knowledge/graph", handler.HandleKnowledgeGraph)
	mux.HandleFunc("GET /api/knowledge/tags", handler.HandleKnowledgeTags)
	mux.HandleFunc("POST /api/knowledge/reindex", handler.HandleKnowledgeReindex)
	mux.HandleFunc("POST /api/knowledge/curate", handler.HandleKnowledgeCurate)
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
	// The token guards the API, not the page: the viewer shell stays open so a
	// browser can load the page and be asked for the token. openWithoutToken
	// holds the list, and it fails closed for anything under /api/.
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

	lifecycle := newServeLifecycle(server, bundle, stopStreams)
	lifecycle.closeHandler = handler.Close
	lifecycle.run(exitWithParent)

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

// runLearnCLI parses `heron knowledge <session-id> [--flow] [--model]` and runs
// one incremental digest pass for that session.
