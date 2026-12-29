package script

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ToolName is the name the model sees. It is also the recursion guard's key and
// the name the runtime uses to decide whether to publish a gate, so it is
// declared once here and referenced from the agent package.
//
// The tool takes one program and runs it — closer to a code-execution surface
// than to a shell script, and every comparable agent stack names that surface
// after code execution (code mode, CodeAgent, Programmatic Tool Calling).
// "REPL" is the name a reader arrives at fastest, even though this is not an
// interactive read-eval-print loop: there is no session, each call starts a
// fresh interpreter and replays for recovery.
const ToolName = "REPL"

// CatalogSource renders the catalog for a set of tool names. A nil slice means
// "every tool this instance can see", which is what the fallback path uses when
// the caller did not publish a whitelist.
type CatalogSource func(names []string) []CatalogTool

// ScriptTool exposes the sandbox as a single tool. It is the only tool the
// model sees in a Code Mode surface; everything else is reached through it.
//
// It deliberately owns no execution state: the runner, the replay store and the
// catalog are injected so this type stays a thin adapter between the tool
// protocol and the engine.
type ScriptTool struct {
	caller  ToolCaller
	store   StepStore
	catalog CatalogSource
	opts    Options
}

// Options configures one Script tool instance.
type Options struct {
	// Timeout bounds a single execution when the caller does not ask for one.
	Timeout time.Duration
	// MaxSteps bounds inner tool calls per execution.
	MaxSteps int
	// MaxOutput bounds returned text plus console output.
	MaxOutput int
	// CatalogBudget bounds the rendered catalog in the `code` description.
	CatalogBudget int
	// Progress receives one notification per inner tool call as it starts, so
	// a long-running program is observable instead of silent until it ends.
	Progress func(step int, tool string)
	// SpecOf reports how a tool may be scheduled. The engine uses it to decide
	// whether a call is effectful, which decides whether a replay may repeat it.
	// When nil every call is treated as effectful, which is slower but safe.
	SpecOf func(name string) types.ToolExecutionSpec
}

// ResultStore persists a script's full output when the model-facing preview is
// capped, and serves bounded slices of it back to the program.
type ResultStore interface {
	WriteResult(ctx context.Context, id, body string) (ref string, lines int, err error)
	ReadResult(ctx context.Context, ref string, offset, maxBytes int) (text string, totalBytes int, nextOffset int, err error)
}

// specAdapter turns the injected lookup into the engine's SpecProvider.
type specAdapter func(name string) types.ToolExecutionSpec

func (s specAdapter) ExecutionSpec(name string) types.ToolExecutionSpec { return s(name) }

// composedCaller lets the runner see both the execution path and the scheduling
// spec, which may come from different places (the gate from the context, the
// spec from the registry).
type composedCaller struct {
	call ToolCaller
	spec SpecProvider
}

func (c composedCaller) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	return c.call.Execute(ctx, name, args)
}

func (c composedCaller) ExecutionSpec(name string) types.ToolExecutionSpec {
	if c.spec == nil {
		return types.ToolExecutionSpec{}
	}
	return c.spec.ExecutionSpec(name)
}

// NewScriptTool wires the adapter. catalog may be nil, in which case the
// description carries only the static contract; that is the shape used by tests.
func NewScriptTool(caller ToolCaller, store StepStore, catalog CatalogSource, opts Options) *ScriptTool {
	return &ScriptTool{caller: caller, store: store, catalog: catalog, opts: opts}
}

func (t *ScriptTool) Name() string { return ToolName }

// Description states the contract, not the catalog. The catalog is per-session
// (it depends on the agent's tool whitelist) and is rendered into the code
// parameter instead, so it is not cached in a static string.
func (t *ScriptTool) Description() string {
	return "Run a JavaScript program that calls this session's tools synchronously. " +
		"Intermediate results stay inside the program; only the returned value and console output come back. " +
		"Use it for batch work: scan many files, aggregate, filter, then return only the conclusion."
}

// Parameters mirrors what the model must know before writing code. It carries
// the static contract only: the catalog is injected into the schema by the
// runtime (CodeDescriptionFor), because rendering it here would make
// Parameters() re-enter the registry — and the registry holds this tool.
func (t *ScriptTool) Parameters() map[string]any {
	return map[string]any{
		"code": map[string]any{
			"type":        "string",
			"description": t.contractText(),
		},
		"timeout_ms": map[string]any{
			"type":        "integer",
			"description": "Compute budget in milliseconds. Tool calls do not count against it. Default 300000, max 1800000.",
		},
		// Set by the approval resume path, never by the model: the resumed turn
		// re-issues the same program and these two values are what let it replay the
		// finished steps and run exactly the approved one. They are declared here
		// because the validator rejects parameters a tool does not know.
		"resume_script_id": map[string]any{
			"type":        "string",
			"description": "Internal: the paused program this approval resumes.",
		},
		"resume_step": map[string]any{
			"type":        "integer",
			"description": "Internal: the step the approval covers.",
		},
	}
}

// NeedsApproval is false because a program is not itself a capability question: its
// steps are judged one by one as they run (see TurnLoop.toolDecision), and a step
// that needs a human pauses the program instead of failing it. A constant true here
// made every REPL call need a human regardless of content, which carried no
// information and trained everyone to click through it.
func (t *ScriptTool) NeedsApproval() bool { return false }

// Execution is serial: a program may write, and running it beside another tool
// call would make the write order depend on scheduling.
func (t *ScriptTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

// CodeDescription renders the catalog for the model-facing schema. The agent
// runtime calls it while building tool schemas; tests call it directly.
func (t *ScriptTool) CodeDescription() string { return t.codeDescription(nil) }

// CodeDescriptionFor renders the catalog restricted to the tools one agent may
// use. The runtime has the agent config when it builds schemas, so this is where
// the listing gets narrowed: a catalog that advertises tools the agent cannot
// call teaches the model that the refusal is unreliable.
func (t *ScriptTool) CodeDescriptionFor(names []string) string {
	if len(names) == 0 {
		return t.codeDescription(nil)
	}
	return t.codeDescription(names)
}

func (t *ScriptTool) codeDescription(names []string) string {
	var b strings.Builder
	b.WriteString(t.contractText())

	if t.catalog == nil {
		return b.String()
	}
	entries := t.catalog(names)
	if len(entries) == 0 {
		return b.String()
	}
	b.WriteString("\nAvailable tools:\n")
	b.WriteString(RenderCatalog(entries, t.opts.CatalogBudget))
	return b.String()
}

// contractText is the part of the description that never depends on the
// session. Splitting it out is what lets Parameters() stay pure: a description
// that calls the catalog would recurse through the registry.
func (t *ScriptTool) contractText() string {
	var b strings.Builder
	b.WriteString("JavaScript program body, synchronous only. It runs as a function body, so `return` is allowed and top-level declarations are local.\n")
	b.WriteString("Contract:\n")
	b.WriteString("- SYNC ONLY: tools are synchronous — call `const r = tools.Read({file: \"x\"})` directly; a leading `await` and `Promise.all([...])` are accepted as synchronous no-ops, but there are no real Promises, async functions or timers.\n")
	b.WriteString("- The tools bound here are this Agent's sandbox tools; most are also offered as direct calls at the conversation layer.\n")
	b.WriteString("- Direct tools are the normal path for one-off steps, and several independent read-only tool calls can be issued in one response (the engine runs them concurrently). " +
		"Worth a program: related multi-step work — the same operation over many items (a loop over files/rows), filtering/aggregation where intermediate output should stay out of context, or a later step depending on an earlier result.\n")
	b.WriteString("- Every tool returns {ok, content, metadata?}; failures throw a ToolCallError you can catch.\n")
	b.WriteString("- Only the returned value and console.log output are sent back. Return a small answer, e.g. `return {count: hits.length, files: hits.slice(0, 20)}`; never console.log or return a whole large tool result.\n")
	b.WriteString("- Results larger than the output budget keep a head/tail preview; the full text is saved under `.agents/data/tool-results/` and can be read in slices with `tools.ReadResult({ref, offset, max_bytes})`.\n")
	b.WriteString("- Batch independent calls with `tools.all([{name, args}, ...])`: read-only members run concurrently, results come back in the same order. Never batch calls that depend on each other.\n")
	b.WriteString("- No require, no fs, no fetch. All side effects go through tools.\n")
	b.WriteString("- Date.now() and Math.random() are pinned so a rerun takes the same path. Do not use new Date().\n")
	b.WriteString("- Write an existing file with mode \"edit\" (old_text + base_revision from Read); mode \"replace\" overwrites the whole file.\n")
	b.WriteString("- Use template literals or escape newlines in multi-line shell commands; a literal newline inside a double-quoted string is a JavaScript syntax error.\n")
	b.WriteString("- Do not read engine runtime files under `.agents/data/` with Read or Bash; use TeamSession and flow records for task state, and tools.ReadResult for saved results. The exception is this session's temporary directory (`$HERON_TMP_DIR` in Bash; `$HERON_FLOW_SESSION_ID` names the session), which you may read and write for intermediate files.\n")
	return b.String()
}

// gateCaller adapts the caller-side Gate to the engine's ToolCaller.
type gateCaller struct{ gate Gate }

func (g gateCaller) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	return g.gate(ctx, name, args)
}

// Execute runs one program.
func (t *ScriptTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	code, _ := params["code"].(string)
	if strings.TrimSpace(code) == "" {
		return &types.ToolResult{Success: false, Error: "code parameter is required"}, nil
	}
	if t.caller == nil {
		return &types.ToolResult{Success: false, Error: "tool executor is not configured"}, nil
	}

	// The visible set comes from the context when the runtime published one: the
	// agent's whitelist is per-turn state, so the tool itself cannot know it.
	names := ToolNamesFromContext(ctx)
	if len(names) == 0 && t.catalog != nil {
		for _, e := range t.catalog(nil) {
			if e.Name == ToolName {
				// Never bind the tool to itself: a nested script would get its own
				// budget and replay log, and the outer step count would stop
				// describing the work.
				continue
			}
			names = append(names, e.Name)
		}
	}

	scriptID := scriptIDOf(code)
	timeout := t.opts.Timeout
	if ms, ok := numberParam(params, "timeout_ms"); ok {
		timeout = time.Duration(ms) * time.Millisecond
	}

	// Prefer the caller-side gate: it is the only path that keeps policy, the
	// bash gate, hooks and approvals in force for inner calls. The bare caller
	// is the fallback for tests and for hosts that have no gate to publish.
	caller := t.caller
	if gate, ok := GateFromContext(ctx); ok {
		caller = gateCaller{gate: gate}
	}
	var spec SpecProvider
	if t.opts.SpecOf != nil {
		spec = specAdapter(t.opts.SpecOf)
	} else if provider, ok := t.caller.(SpecProvider); ok {
		spec = provider
	}

	// A resumed run is the same program with one step already answered for. The
	// replay log skips everything that finished, so the step executes exactly once.
	var approvedStep *int
	if id, _ := params["resume_script_id"].(string); id == scriptID {
		if step, ok := numberParam(params, "resume_step"); ok {
			value := int(step)
			approvedStep = &value
		}
	}

	modelLimit := t.opts.MaxOutput
	if modelLimit <= 0 {
		modelLimit = MaxOutputBytes
	}
	captureLimit := MaxCaptureBytes
	if modelLimit > captureLimit {
		captureLimit = modelLimit
	}
	var readResult func(ref string, offset, maxBytes int) (string, int, int, error)
	if store, ok := t.store.(ResultStore); ok {
		readResult = func(ref string, offset, maxBytes int) (string, int, int, error) {
			return store.ReadResult(ctx, ref, offset, maxBytes)
		}
	}

	runner := &Runner{Caller: composedCaller{call: caller, spec: spec}, Store: t.store}
	ex, err := runner.Run(ctx, RunRequest{
		ScriptID:     scriptID,
		Code:         code,
		Timeout:      timeout,
		MaxSteps:     t.opts.MaxSteps,
		MaxOutput:    captureLimit,
		ReadResult:   readResult,
		ToolNames:    names,
		ApprovedStep: approvedStep,
		Progress:     t.opts.Progress,
	})

	// A pause is not a failure: the program did nothing at the gated step and will
	// be resumed. Reporting it as a pending approval is what lets the turn park
	// instead of telling the model its program broke.
	if ex.Paused != nil {
		paused := ex.Paused
		return &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf("%s paused at step %d: %s needs approval",
				ToolName, paused.Step, paused.Tool),
			Metadata: map[string]any{
				"paused":    true,
				"script_id": paused.ScriptID,
				"step":      paused.Step,
				"tool":      paused.Tool,
			},
			// ToolName is the tool being parked — the program — not the inner call.
			// The resume path re-issues exactly this tool with these arguments, so
			// naming the inner tool would resume by calling, say, Write with a
			// program's arguments (observed: `parameter "file" is required`).
			PendingApproval: &types.AgentPendingApproval{
				ToolName:    ToolName,
				Arguments:   paused.Args,
				Reason:      fmt.Sprintf("%s (paused at step %d: %s)", paused.Reason, paused.Step, paused.Tool),
				RequestedAt: time.Now().UTC(),
				Channel:     "agent",
			},
			Next: &types.Route{Action: types.NextWaitApproval, Reason: paused.Reason},
		}, nil
	}

	result := &types.ToolResult{
		Success:      err == nil,
		Content:      t.renderContent(ex),
		Metadata:     t.metadata(ex),
		WorkspaceOps: collectWorkspaceOps(ex.Steps),
	}
	// One approval covers every use of a capability in this program. Recording
	// the count on the result is what makes that auditable afterwards: without
	// it the transcript shows one question and N side effects with nothing tying
	// them together.
	if grant := GrantFromContext(ctx); grant != nil {
		if result.Metadata == nil {
			result.Metadata = map[string]any{}
		}
		result.Metadata["approved_capabilities"] = grant.Covered()
		if usage := grant.Usage(); len(usage) > 0 {
			result.Metadata["approved_calls"] = usage
		}
	}
	if err != nil {
		result.Error = err.Error()
		if ex.TimedOut {
			result.Error = fmt.Sprintf(
				"script timed out after %s of compute budget (%d steps completed%s); partial console output follows",
				ClampTimeout(timeout), len(ex.Steps), lastStepSuffix(ex.Steps))
		}
		result.ErrorClass = ex.ErrorClass
		if result.ErrorClass == "" {
			if ex.TimedOut {
				result.ErrorClass = types.ToolErrorTimeout
			} else {
				result.ErrorClass = types.ClassifyToolError(err.Error())
			}
		}
		if result.Content == "" {
			result.Content = err.Error()
		}
	}
	// A single-call round hints at batching: the round already paid a full
	// model turn for one query, and the mechanism to do several at once
	// (tools.all) is one line away. It is a hint, not a rule: the call and its
	// result stay valid.
	if err == nil && result.Success && len(ex.Steps) == 1 && batchableHintTool(ex.Steps[0].ToolName) {
		result.Content += "\n[hint] this program made a single tool call; independent calls can be batched in one program with tools.all([...]) to save rounds."
	}
	resultID := scriptID
	if scope, ok := types.ToolScopeFromContext(ctx); ok {
		parts := make([]string, 0, 3)
		for _, part := range []string{scope.FlowSessionID, scope.TeamID, scope.AgentID} {
			if strings.TrimSpace(part) != "" {
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			resultID = strings.Join(parts, "-") + "-" + scriptID
		}
	}
	t.applyModelCap(ctx, result, resultID, modelLimit)
	return result, nil
}

// applyModelCap keeps the model-facing content within limit; the full text is
// saved to the result store and referenced so it can be read back in slices.
func (t *ScriptTool) applyModelCap(ctx context.Context, result *types.ToolResult, id string, limit int) {
	if result == nil || limit <= 0 || len(result.Content) <= limit {
		return
	}
	full := result.Content
	ref := ""
	lines := 0
	if store, ok := t.store.(ResultStore); ok {
		if written, n, err := store.WriteResult(ctx, id, full); err == nil {
			ref, lines = written, n
		}
	}
	preview, omitted := truncatePreview(full, limit, ref)
	result.Content = preview
	result.LogContent = full
	if result.Metadata == nil {
		result.Metadata = map[string]any{}
	}
	result.Metadata["result_truncated"] = true
	result.Metadata["result_bytes"] = len(full)
	result.Metadata["result_lines"] = lines
	result.Metadata["result_omitted_bytes"] = omitted
	if ref != "" {
		result.Metadata["result_ref"] = ref
	}
}

// truncatePreview keeps the head and tail of full, with a notice naming the
// spilled ref and how to page it when one exists.
func truncatePreview(full string, limit int, ref string) (string, int) {
	if limit <= 0 || len(full) <= limit {
		return full, 0
	}
	headLimit := limit * 2 / 3
	tailLimit := limit - headLimit
	head, _ := truncateText(full, headLimit)
	tailStart := len(full) - tailLimit
	if tailStart < 0 {
		tailStart = 0
	}
	for tailStart < len(full) && !utf8Start(full[tailStart]) {
		tailStart++
	}
	tail := full[tailStart:]
	omitted := len(full) - len(head) - len(tail)
	if omitted < 0 {
		omitted = 0
	}
	notice := fmt.Sprintf("\n[output truncated: %d bytes omitted", omitted)
	if ref != "" {
		notice += fmt.Sprintf(
			"; full result saved at %s; read it in slices with tools.ReadResult({ref: %q, offset: 0, max_bytes: %d})",
			ref, ref, DefaultResultReadBytes)
	}
	notice += "]\n"
	return head + notice + tail, omitted
}

// renderContent is what the model reads. The returned value comes first because
// it is the answer; console output follows because it is usually diagnostics.
func (t *ScriptTool) renderContent(ex Execution) string {
	var b strings.Builder
	if ex.Value != "" {
		b.WriteString(ex.Value)
	}
	if len(ex.Console) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("console:\n")
		b.WriteString(strings.Join(ex.Console, "\n"))
	}
	if ex.Truncated {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("[output truncated at the configured limit]")
	}
	return b.String()
}

// metadata is the machine-readable half: how many inner calls landed, whether
// the run was cut short, and what the replay key was.
func lastStepSuffix(steps []StepRecord) string {
	if len(steps) == 0 {
		return ""
	}
	return ", last tool: " + steps[len(steps)-1].ToolName
}

func (t *ScriptTool) metadata(ex Execution) map[string]any {
	meta := map[string]any{"steps": len(ex.Steps), "elapsed_ms": ex.Elapsed.Milliseconds()}
	if ex.Canceled {
		meta["canceled"] = true
	}
	if ex.TimedOut {
		meta["timed_out"] = true
	}
	if ex.Truncated {
		meta["truncated"] = true
	}
	if len(ex.Steps) > 0 {
		calls := make([]map[string]any, 0, len(ex.Steps))
		for _, step := range ex.Steps {
			calls = append(calls, map[string]any{
				"step": step.Step,
				"tool": step.ToolName,
			})
		}
		meta["calls"] = calls
	}
	return meta
}

// collectWorkspaceOps lifts inner write bookkeeping to the outer result. Without
// this the turn's file history would miss every write a script performed.
func collectWorkspaceOps(steps []StepRecord) []types.WorkspaceOperation {
	var ops []types.WorkspaceOperation
	for _, step := range steps {
		if step.Result == nil {
			continue
		}
		ops = append(ops, step.Result.WorkspaceOps...)
	}
	return ops
}

// scriptIDOf derives the replay key from the program text. Two identical
// programs in one session therefore share a replay log, which is correct: the
// same code over the same tool results must produce the same outcome. The store
// is scoped per session, so nothing leaks across conversations.
func scriptIDOf(code string) string {
	sum := sha256.Sum256([]byte(code))
	return "script-" + hex.EncodeToString(sum[:12])
}

// ScriptID is scriptIDOf for callers outside this package. The runtime stamps it
// on the REPL call's own event, which is the only thing that ties that call to
// the inner calls carrying the same id as `script_call_id`.
func ScriptID(code string) string {
	return scriptIDOf(code)
}

func numberParam(params map[string]any, key string) (int64, bool) {
	raw, ok := params[key]
	if !ok {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return int64(v), true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case jsonNumber:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
}

// jsonNumber matches encoding/json's number type without importing it here for
// a single type assertion.
type jsonNumber interface{ Int64() (int64, error) }

func (t *ScriptTool) String() string { return fmt.Sprintf("REPL(budget=%d)", t.opts.CatalogBudget) }

// batchableHintTool reports whether a single call of this tool is likely one of
// several independent queries (reads, searches, shell lookups). Write calls are
// single by nature and are not hinted.
func batchableHintTool(name string) bool {
	switch name {
	case "Read", "Grep", "Glob", "CodeNav", "Bash":
		return true
	}
	return false
}
