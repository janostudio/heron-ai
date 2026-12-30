package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/prompt"
	"github.com/heron-ai/heron-engine/internal/runtime/flow"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func resolveWebAPIKey(definitions *types.Definitions) string {
	if definitions == nil {
		return ""
	}
	if key := strings.TrimSpace(definitions.Web.APIKey); key != "" {
		return key
	}
	return strings.TrimSpace(definitions.Env[webAPIKeyEnv])
}

// newWebHTTPClient 返回 web 工具专用的 HTTP client。
//
// 这里刻意不设 client 级 Timeout：fetch 的默认超时是 45s，比任何写死的 client
// 超时都容易被提前截断（曾经是 30s，45s 的语义被吃掉一半）。超时统一由 tool 层
// 的 withWebTimeout 用 context 控制，配置里的 timeout_ms 才能真正生效。外层还
// 有执行器的兜底超时兜住卡死的请求，不会无限挂住 AgentTurn。
func newWebHTTPClient() *http.Client {
	return &http.Client{}
}

// terminalReplayWorkers bounds the startup replay of terminal durable tasks.
// Each replay can resume a session, so the pool is deliberately small: the
// replay recovers answers finished just before a restart, it is not a backlog
// to work through at full speed.
const terminalReplayWorkers = 4

// replayTerminalTasks hands terminal tasks to handle with a bounded number of
// goroutines.
//
// The handle runs on a detached context on purpose: the replay must not be
// cancelled by whatever deadline the caller gave BuildRuntime, because the
// answers it re-delivers would then be lost until the next restart. What is
// bounded here is only how many run at once.
func replayTerminalTasks(tasks []types.ToolTask, handle func(context.Context, types.ToolTask)) {
	if len(tasks) == 0 {
		return
	}
	workers := terminalReplayWorkers
	if len(tasks) < workers {
		workers = len(tasks)
	}
	queue := make(chan types.ToolTask)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for task := range queue {
				handle(context.Background(), task)
			}
		}()
	}
	for _, task := range tasks {
		queue <- task
	}
	close(queue)
	wg.Wait()
}

func (b *RuntimeBundle) Close() error {
	if b == nil {
		return nil
	}
	// Stop the runtime's own background work first (the wake-up scheduler loop
	// and the turns it started). Turns and Teams the caller accepted are not
	// cancelled here: outliving a request is what makes accept-then-answer
	// work, and they have their own cancellation path.
	if stopper, ok := b.Flow.(types.FlowRuntimeStopper); ok {
		stopper.Stop()
	}
	// The session writer's replay cache charges the process-wide memory budget;
	// releasing it gives back the bytes and unregisters its eviction listener.
	if releaser, ok := b.Sessions.(interface{ Release() }); ok {
		releaser.Release()
	}
	if b.MCP == nil {
		return nil
	}
	return b.MCP.Close()
}

// Poll parameters for the Tool wake-up below. The first poll is immediate, so
// a turn that has already flushed waiting_tool is resumed in microseconds;
// the delay then doubles so a turn that is still writing its checkpoint is
// re-read tens of times per minute instead of thousands.
const (
	toolWakeupMinDelay = 20 * time.Millisecond
	toolWakeupMaxDelay = time.Second
)

// toolWakeupWaitLimit is how long one completion callback waits for its Flow
// session to reach waiting_tool before reporting the wake-up as lost. A turn
// can legitimately need a long time to flush: the Agent checkpoint, the Team
// waiting-tool event and the session event are separate writes, and a slow
// disk or a slow model stream stretches all of them. Two seconds (the old
// fixed retry window) is not a safe bound; one minute is, and it costs nothing
// because the callback already runs on its own goroutine. It is a var so tests
// can shorten it.
var toolWakeupWaitLimit = 60 * time.Second

// wakeFlowOnToolTaskDone resumes the Flow session that is parked in
// waiting_tool for a durable async tool task that has just finished.
//
// # Why it has to wait
//
// The task completes on its own goroutine, so it can finish before the Agent
// checkpoint and the Team waiting-tool event are flushed. The wake-up must
// therefore wait for the session to actually reach waiting_tool: resuming too
// early fails, and giving up leaves the session parked in waiting_tool with no
// further callback scheduled — the session stops responding and nothing in the
// logs says why.
//
// # What it waits for, and when it stops early
//
// It consumes the wake-up only in waiting_tool, which is the existing
// contract. waiting_input, waiting_approval and the terminal states return
// immediately: none of them is a durable Tool wake-up, and resuming any of
// them would invent a turn the user did not ask for. While the session is
// still created/running (or not yet readable) the wait continues, bounded by
// toolWakeupWaitLimit and by the caller's context.
//
// # Why the bound is loud
//
// If the bound is reached the wake-up is still not delivered, so the function
// logs a warning carrying the session, the task and the last status observed,
// and returns an error describing the same. The task stays terminal in the
// durable store, so the wake-up is re-driven by the startup re-scan on the
// next start rather than being lost for good — but an operator has to be able
// to see that it happened, which is the whole point of the log.
// teamResultReplayWindow bounds how old a finished Team task may be for the
// startup re-scan to deliver it.
const teamResultReplayWindow = 10 * time.Minute

// teamResultReplayable reports whether a terminal TeamRun task is recent
// enough to resume. A task without FinishedAt was terminated without a stamp
// (older records, restart recovery); its transcript is usually gone as well,
// so replaying it on every start only repeats the same resume error.
func teamResultReplayable(task types.ToolTask) bool {
	if task.FinishedAt == nil {
		return false
	}
	return time.Since(*task.FinishedAt) <= teamResultReplayWindow
}

// teamResultSignal reconstructs what a Team call returned from its task record.
func teamResultSignal(task types.ToolTask) flow.TeamResultSignal {
	signal := flow.TeamResultSignal{
		TaskID:     task.ID,
		TeamID:     stringFromAny(task.Arguments["team_id"]),
		CallerTeam: stringFromAny(task.Arguments["caller_team"]),
		CallID:     stringFromAny(task.Arguments["call_id"]),
		Error:      task.Error,
		Failed:     task.Status == types.ToolTaskFailed,
	}
	if dispatchedBy, ok := task.Arguments["dispatched_by"].(map[string]any); ok {
		signal.CallerSessionID = stringFromAny(dispatchedBy["team_session_id"])
	}
	if task.Result != nil && !task.Result.Success {
		signal.Failed = true
	}
	if task.Result != nil && task.Result.Metadata != nil {
		if quiet, ok := task.Result.Metadata["quiet"].(bool); ok && quiet {
			signal.Quiet = true
		}
		// The Team tool's result carries record names as metadata; it is the
		// shape the caller's State settlement reads. Older results only had
		// the JSON envelope or the footer, read below.
		signal.Records = stringListFromAny(task.Result.Metadata["records"])
	}
	if task.Result != nil {
		var payload struct {
			Status  string   `json:"status"`
			Reply   string   `json:"reply"`
			Records []string `json:"records"`
			Error   string   `json:"error"`
		}
		if err := json.Unmarshal([]byte(task.Result.Content), &payload); err == nil {
			signal.Status = payload.Status
			signal.Reply = payload.Reply
			if len(signal.Records) == 0 {
				signal.Records = payload.Records
			}
			if payload.Error != "" {
				signal.Error = payload.Error
			}
		} else {
			// A result the caller cannot parse still has to reach the model:
			// hand the raw text over rather than an empty answer.
			signal.Reply = task.Result.Content
			if len(signal.Records) == 0 {
				signal.Records = recordsFromOutcomeFooter(task.Result.Content)
			}
		}
	}
	if signal.Status == "" {
		if signal.Error != "" {
			signal.Status = "failed"
		} else {
			signal.Status = "done"
		}
	}
	return signal
}

// stringListFromAny reads a list of strings from a metadata or JSON-decoded
// value, accepting both the in-process []string and a generic []any.
func stringListFromAny(value any) []string {
	switch list := value.(type) {
	case []string:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(list))
		for _, raw := range list {
			text, ok := raw.(string)
			if !ok {
				continue
			}
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}

// recordsFromOutcomeFooter reads the record names out of the "(records: A, B)"
// footer of a Team tool result, the shape written before records travelled as
// metadata. The last footer wins: a failure message may quote an earlier one.
func recordsFromOutcomeFooter(content string) []string {
	const prefix = "(records: "
	start := strings.LastIndex(content, prefix)
	if start < 0 {
		return nil
	}
	rest := content[start+len(prefix):]
	end := strings.Index(rest, ")")
	if end < 0 {
		return nil
	}
	var out []string
	for _, name := range strings.Split(rest[:end], ",") {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func stringFromAny(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func wakeFlowOnToolTaskDone(
	ctx context.Context,
	flowRuntime types.FlowRuntime,
	logger logging.Logger,
	task types.ToolTask,
) error {
	waitCtx, cancel := context.WithTimeout(ctx, toolWakeupWaitLimit)
	defer cancel()

	var (
		attempts   int
		lastStatus types.SessionStatus
		lastErr    error
	)
	delay := toolWakeupMinDelay
	for {
		attempts++
		session, statusErr := flowRuntime.Status(waitCtx, task.FlowSessionID)
		switch {
		case statusErr == nil && session.Status == types.SessionWaitingTool:
			lastStatus = session.Status
			// A Resume that leaves the session in waiting_tool means a
			// sibling task in the same Team is still running; that task's
			// own completion callback performs the final resume. Either way
			// this callback is consumed exactly once.
			_, resumeErr := flowRuntime.Resume(waitCtx, task.FlowSessionID, "")
			if resumeErr == nil {
				return nil
			}
			lastErr = resumeErr
		case statusErr == nil &&
			session.Status != types.SessionCreated &&
			session.Status != types.SessionRunning:
			return nil
		case statusErr == nil:
			lastStatus = session.Status
		default:
			lastErr = statusErr
		}

		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				// The caller's context went away: shutdown, or its own
				// deadline. That is not a stuck session, so stay quiet.
				return ctx.Err()
			}
			return lostToolWakeup(logger, task, attempts, lastStatus, lastErr)
		case <-time.After(delay):
		}
		if delay < toolWakeupMaxDelay {
			delay *= 2
			if delay > toolWakeupMaxDelay {
				delay = toolWakeupMaxDelay
			}
		}
	}
}

// lostToolWakeup reports a wake-up that could not be delivered within
// toolWakeupWaitLimit, and returns the same as an error.
func lostToolWakeup(
	logger logging.Logger,
	task types.ToolTask,
	attempts int,
	lastStatus types.SessionStatus,
	lastErr error,
) error {
	observed := string(lastStatus)
	if observed == "" {
		observed = "unknown"
	}
	fields := map[string]any{
		"flow_session_id":     task.FlowSessionID,
		"task_id":             task.ID,
		"task_tool":           task.ToolName,
		"task_status":         string(task.Status),
		"last_session_status": observed,
		"attempts":            attempts,
		"wait_limit":          toolWakeupWaitLimit.String(),
		// The task stays terminal in the durable store, so the wake-up is
		// re-driven by the startup re-scan; an operator can also drive
		// Recover/Resume by hand. Neither is automatic, which is why this is
		// logged rather than swallowed.
		"recovery_hint": "durable task stays terminal; wake-up is retried on next start",
	}
	detail := fmt.Sprintf(
		"tool task %q (%s) finished but flow session %q never reached waiting_tool within %s (last status %q after %d attempts)",
		task.ID, task.ToolName, task.FlowSessionID, toolWakeupWaitLimit, observed, attempts,
	)
	if lastErr != nil {
		fields["last_error"] = lastErr.Error()
		detail += ": " + lastErr.Error()
	}
	logger.Warn("async tool task wake-up was not delivered: "+detail, fields)
	return errors.New(detail)
}

// reloadDefinitions builds the store's reload path from the root and flow path
// the store itself was built for.
//
// The loader is created here, from store.ConfigRoot(), rather than by the
// caller, because the two must agree: a reload through a loader rooted
// somewhere else would publish a tree describing different files than the
// store claims, and nothing downstream could tell. The root is absolute (the
// caller resolves it), so a reload does not depend on the process cwd.
//
// The loader's base directory is the config root's PARENT, not the config root.
// ConfigLoader has two families of reads with different anchors:
//
//   - definition reads (teams/, agents/, skills/, rules/) resolve against the
//     config root, which LoadDefinitions derives from the flow path itself;
//   - settings reads (LoadRuntimeLimits, LoadKnowledgeSettings,
//     LoadLoggingSettings) resolve the literal ".agents/settings.json" against
//     the loader's base directory.
//
// Rooting at the config root would make the settings reads look for
// "<configRoot>/.agents/settings.json", which does not exist, and the loader
// would silently fall back to RuntimeLimits defaults. A reload that changed
// nothing would then quietly reset the runtime limits — measured, not
// hypothetical: a fixture with max_team_turns=7 and max_agent_rounds=3
// reloaded as 20 and 200. Using the parent makes ".agents/settings.json"
// resolve to "<configRoot>/settings.json", which is exactly the file the
// cwd-relative startup load read.
func reloadDefinitions(store *types.DefinitionStore) types.DefinitionsReloadFunc {
	root := store.ConfigRoot()
	flow := store.FlowPath()
	if root == "" || flow == "" {
		// A store built without a root/flow (tests, embedded flows) has no
		// source to re-read. Return nil so callers can tell "reload is not
		// wired" from "reload returned nothing".
		return nil
	}
	loader := config.NewConfigLoader(filepath.Dir(root))
	return func(ctx context.Context) (*types.Definitions, error) {
		// settings.json is read through a process-wide cache; a reload must see
		// what is on disk now, or update_settings would be invisible until a
		// restart.
		config.InvalidateSettingsCache()
		return loader.LoadDefinitions(ctx, config.DefinitionsLoadRequest{FlowPath: flow})
	}
}

// NewExecutionLogger builds the rotating logger the runtime installs as its
// global one.
//
// It is exported so a caller can put a working logger in place *before* the
// runtime exists: a startup failure (a flow that no longer loads, an agent whose
// frontmatter is rejected) happens upstream of this package, and without a
// logger it leaves nothing behind but one line on stderr.
func NewExecutionLogger(workspaceRoot, logLevelOverride string) *logging.RotatingLogger {
	return buildLogger(workspaceRoot, logLevelOverride)
}

// buildLogger constructs the global execution logger from .agents/settings.json
// (logging section). It falls back to default settings when the config is
// absent or invalid. logLevelOverride, when non-empty, wins over the config.
func buildLogger(workspaceRoot, logLevelOverride string) *logging.RotatingLogger {
	loader := config.NewConfigLoader(workspaceRoot)
	cfg := loader.LoadLoggingSettings()
	if strings.TrimSpace(logLevelOverride) != "" {
		cfg.Level = logLevelOverride
	}
	return logging.NewRotatingLogger(workspaceRoot, logging.Config{
		Level:         cfg.Level,
		Dir:           cfg.Dir,
		MaxFileSize:   cfg.MaxFileSize,
		MaxBackups:    cfg.MaxBackups,
		RetentionDays: cfg.RetentionDays,
	})
}

type promptAdapter struct {
	renderer *prompt.PromptRenderer
}

func (a promptAdapter) Render(
	agentConfig types.AgentConfig,
	req types.AgentRequest,
	renderContext agent.RenderContext,
) ([]types.Message, error) {
	return a.renderer.Render(
		agentConfig,
		req,
		prompt.RenderContext{
			Variables:     renderContext.Variables,
			ContextBlocks: renderContext.ContextBlocks,
		},
	)
}
