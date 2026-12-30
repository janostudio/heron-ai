package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TeamToolName is the tool a model calls to hand work to another Team.
//
// Collaboration is an asynchronous tool, not a separate messaging mechanism:
// the call returns a task handle immediately, the caller's loop ends, the user
// can keep talking, and the Team's answer comes back as a tool result in the
// same conversation. Every existing async-tool property applies unchanged
// (durable task store, completion callback, recovery).
const TeamToolName = "Team"

// TeamRunToolName is the internal durable task that actually runs the Team. It
// is never registered in the tool registry, so a model cannot call it: only a
// task created by TeamTool reaches this name.
const TeamRunToolName = types.ToolNameTeamRun

// TeamTool exposes Team calls to the model.
type TeamTool struct {
	runner       types.TeamRunner
	tasks        *AsyncToolExecutor
	catalog      types.TeamCatalog
	continuation types.TaskContinuationResolver
	states       *state.Store
}

// SetStateStore wires the Agent state store used to validate todo_refs
// against the caller's open next_steps.
func (t *TeamTool) SetStateStore(store *state.Store) {
	if t == nil {
		return
	}
	t.states = store
}

func NewTeamTool(runner types.TeamRunner) *TeamTool {
	return &TeamTool{runner: runner}
}

// SetCatalog wires the Flow graph so a dispatch can record the callee's
// lifecycle alongside the task. Optional: without it the queue treats every
// target as shared and serializes, which is slower but never wrong.
func (t *TeamTool) SetCatalog(catalog types.TeamCatalog) {
	if t == nil {
		return
	}
	t.catalog = catalog
	if resolver, ok := catalog.(types.TaskContinuationResolver); ok {
		t.continuation = resolver
	}
}

// SetRunner wires the executor after the flow runtime exists. The Flow runtime
// is built after the tool registry, so this cannot be a constructor argument.
func (t *TeamTool) SetRunner(runner types.TeamRunner) {
	if t == nil {
		return
	}
	t.runner = runner
}

func (t *TeamTool) SetTaskRunner(runner *AsyncToolExecutor) {
	if t == nil {
		return
	}
	t.tasks = runner
}

func (t *TeamTool) Name() string { return TeamToolName }

func (t *TeamTool) Description() string {
	return "Hand work to another Team. Runs in the background and returns a task handle immediately; " +
		"the Team's answer arrives later as the result of this call. " +
		"Use it for work that belongs to another Team's responsibility instead of doing it yourself."
}

func (t *TeamTool) Parameters() map[string]any {
	return map[string]any{
		"description": map[string]any{
			"type":        "string",
			"description": "A short (3-5 word) description of the task, shown to the user while it runs",
		},
		"prompt": map[string]any{
			"type":        "string",
			"description": "The task for the Team to perform: goal, evidence, scope, acceptance criteria, authorization",
		},
		"subagent_type": map[string]any{
			"type":        "string",
			"description": "The Team to hand the work to; the enum lists every target this Agent may activate",
		},
		"task_key": map[string]any{
			"type":        "string",
			"description": "Business key of this task (e.g. repoA-143). Required when the target Team uses lifecycle isolated: the same key continues the same Team instance later.",
		},
		"continue_of": map[string]any{
			"type": "string",
			"description": "Continue an existing isolated task instead of starting a new one: its task_key, or \"last\" for the most recent task this instance dispatched to the target Team. " +
				"The engine resolves it to the task_key and reopens the instance if it was closed; alternatives to task_key, not combined with a different one.",
		},
		"run_in_background": map[string]any{
			"type":        "boolean",
			"description": "Run the Team without blocking this turn (default true)",
		},
		"fresh_context": map[string]any{
			"type":        "boolean",
			"description": "Start the target Team's instance from a fresh conversation (default false): it keeps its task_key and records, but the earlier turns are not sent to the model again. Use it when the same task moves to a new phase whose earlier work is already summarised by records.",
		},
		"params": map[string]any{
			"type": "object",
			"description": "Structured values this dispatch hands to the Team's command calls and prompt (e.g. worktree_action, repo, task, branch). " +
				"A command call reads them as ${dispatch.<key>}; they belong to this dispatch, not to a record, so the Team can start without waiting for your turn to end.",
		},
		"records": map[string]any{
			"type":        "array",
			"description": "Flow record names to hand to the Team as structured input, in addition to what its binding inputs declare. Name only records you can read or produced yourself; the callee reads them without declaring them in its inputs.",
		},
		"todo_refs": map[string]any{
			"type":        "array",
			"description": "Open todo refs from your own State next_steps that this dispatch works on (e.g. [\"B1\",\"B3\"]). The engine rejects a ref that is not open, and shows them on your task ledger.",
		},
		"dedupe_key": map[string]any{
			"type":        "string",
			"description": "Optional identity for one logical dispatch (e.g. \"check:task-1:rev-abc\"). A second dispatch from this instance to the same Team with the same key returns the earlier outcome or handle instead of starting another turn.",
		},
	}
}

func (t *TeamTool) NeedsApproval() bool { return false }

// Execute never runs the Team inline. It records a durable task and returns the
// handle, so the caller's loop can finish and the user keeps control until the
// answer is ready.
func (t *TeamTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.runner == nil {
		return teamError("Team tool is not configured"), nil
	}
	teamID := strings.TrimSpace(stringParam(params, "subagent_type"))
	if teamID == "" {
		return teamError("Team requires a subagent_type (the Team to hand the work to)"), nil
	}
	promptText := strings.TrimSpace(stringParam(params, "prompt"))
	if promptText == "" {
		return teamError("Team requires a prompt describing the task"), nil
	}
	summary := strings.TrimSpace(stringParam(params, "description"))
	item := any(promptText)
	// Reach is the Flow's decision, not the model's: a Team may hand work only
	// to the targets its binding declares. The schema narrows the choice; this
	// check is the enforcement behind it, because a model can still write a
	// name the schema never offered.
	if identity := spawnIdentityFromContext(ctx); identity != nil && len(identity.req.AllowedTeams) > 0 {
		if !containsTeam(identity.req.AllowedTeams, teamID) {
			return teamError(fmt.Sprintf(
				"team %q is not reachable from %q; this Team may hand work to: %s",
				teamID, identity.req.TeamID, strings.Join(identity.req.AllowedTeams, ", "))), nil
		}
	}
	if err := t.validateDispatchParams(ctx, teamID, params); err != nil {
		return teamError(err.Error()), nil
	}
	todoRefs := normalizeTodoRefs(stringListParam(params, "todo_refs"))
	dedupeKey := strings.TrimSpace(stringParam(params, "dedupe_key"))
	if len(todoRefs) > 0 {
		if err := t.validateTodoRefs(ctx, todoRefs); err != nil {
			return teamError(err.Error()), nil
		}
	}
	if dedupeKey != "" {
		if reused := t.reuseDedupeDispatch(ctx, teamID, dedupeKey); reused != nil {
			return reused, nil
		}
	}
	spec := teamCallSpecFromContext(ctx, teamID, item)
	spec.Summary = summary
	taskKey := strings.TrimSpace(stringParam(params, "task_key"))
	continuing := strings.TrimSpace(stringParam(params, "continue_of"))
	if continuing != "" {
		resolved, err := t.resolveContinuation(ctx, teamID, continuing)
		if err != nil {
			return teamError(err.Error()), nil
		}
		if taskKey != "" && taskKey != resolved {
			return teamError(fmt.Sprintf(
				"task_key %q and continue_of %q point to different tasks; pass only one of them", taskKey, continuing)), nil
		}
		taskKey = resolved
	}
	spec.TaskKey = taskKey
	spec.DispatchParams = stringMapParam(params, "params")
	if freshContext, _ := params["fresh_context"].(bool); freshContext {
		if spec.DispatchParams == nil {
			spec.DispatchParams = map[string]string{}
		}
		spec.DispatchParams["fresh_context"] = "true"
	}
	spec.Records = stringListParam(params, "records")
	spec.TodoRefs = todoRefs
	spec.DedupeKey = dedupeKey
	spec.DispatchedAt = time.Now().UTC()
	if since := types.RecordScopeSinceFromContext(ctx); !since.IsZero() {
		spec.RecordSince = since
	}

	if t.tasks == nil {
		// No durable task runner (unit tests, or an engine built without one):
		// run inline rather than pretending to accept work nobody will finish.
		outcome, err := t.runner.RunTeam(ctx, spec)
		if err != nil {
			return teamError(err.Error()), nil
		}
		return teamOutcomeResult(spec.TeamID, outcome), nil
	}

	task := types.ToolTask{
		ID:            teamTaskID(spec),
		FlowSessionID: spec.FlowSessionID,
		TeamID:        spec.CallerTeam,
		CallID:        spec.CallID,
		AgentTurnID:   spec.AgentTurnID,
		ToolName:      TeamRunToolName,
		Arguments:     t.teamRunArguments(ctx, spec),
		// A Team call has side effects; an interrupted execution is failed on
		// recovery rather than silently re-run.
		RestartSafe: false,
	}
	if err := t.tasks.Start(ctx, task); err != nil {
		return teamError(fmt.Sprintf("start Team call: %v", err)), nil
	}
	// Say what happens next in the same terms mature subagent tools use: the
	// caller is notified, it must not wait. "Its answer will arrive" read as
	// "this call is still open", and the caller sat in `sleep` loops waiting
	// for it instead of ending the turn.
	content := fmt.Sprintf(
		"Handed to %s. It runs in the background; you will be notified when it finishes. "+
			"Do not wait for it and do not re-dispatch the same task.",
		spec.TeamID,
	)
	if spec.TaskKey != "" {
		content += fmt.Sprintf("\n\n(handle: task_key=%s — keep it to continue the same task)", spec.TaskKey)
	}
	metadata := map[string]any{
		"team_id": spec.TeamID,
		"wait":    false,
	}
	if spec.TaskKey != "" {
		metadata["task_key"] = spec.TaskKey
	}
	return &types.ToolResult{
		Success:  true,
		Content:  string(content),
		Metadata: metadata,
	}, nil
}

func normalizeTodoRefs(refs []string) []string {
	out := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		key := strings.ToUpper(ref)
		if ref == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ref)
	}
	return out
}

// validateDispatchParams rejects a dispatch whose target Team command calls
// reference ${dispatch.<key>} values the caller left out. Catching it here
// returns the error in the caller's own tool result; without this check the
// callee starts, its command calls fail one by one, the whole callee turn is
// marked failed, and the caller only learns about it on a later wake-up.
func (t *TeamTool) validateDispatchParams(ctx context.Context, teamID string, params map[string]any) error {
	if t == nil || t.catalog == nil {
		return nil
	}
	identity := spawnIdentityFromContext(ctx)
	if identity == nil || strings.TrimSpace(identity.req.FlowSessionID) == "" {
		return nil
	}
	entries, err := t.catalog.ListTeams(ctx, types.TeamCatalogSpec{
		FlowSessionID: identity.req.FlowSessionID,
		CallerTeam:    identity.req.TeamID,
	})
	if err != nil {
		return nil
	}
	var required []string
	for _, entry := range entries {
		if entry.TeamID == teamID {
			required = entry.RequiredParams
			break
		}
	}
	if len(required) == 0 {
		return nil
	}
	provided := stringMapParam(params, "params")
	var missing []string
	for _, key := range required {
		if _, ok := provided[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf(
		"team %q requires dispatch params: %s — pass them in params={...} (an intentional empty value must be given as \"\")",
		teamID, strings.Join(missing, ", "))
}

// validateTodoRefs checks every ref names an unfinished next_steps item of the
// caller. A closed or unknown item means the dispatch is working on something
// already done or never planned — the shape a redundant re-dispatch takes.
func (t *TeamTool) validateTodoRefs(ctx context.Context, refs []string) error {
	if t == nil || t.states == nil {
		return nil
	}
	agentID := currentAgentID(ctx)
	if agentID == "" {
		return nil
	}
	store, err := stateStoreForContext(t.states, ctx)
	if err != nil {
		return nil
	}
	open, err := openTodoRefs(ctx, store, agentID)
	if err != nil {
		return nil
	}
	lookup := make(map[string]types.StateItem, len(open))
	for ref, item := range open {
		lookup[strings.ToUpper(strings.TrimSpace(ref))] = item
	}
	var missing []string
	for _, ref := range refs {
		if _, ok := lookup[strings.ToUpper(strings.TrimSpace(ref))]; !ok {
			missing = append(missing, ref)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	openList := strings.Join(sortedTodoRefs(open), ", ")
	if openList == "" {
		openList = "（空）"
	}
	return fmt.Errorf(
		"todo_refs 里这些条目在 State next_steps 中没有处于未完成状态：%s；当前未完成：%s。先用 State(action=\"list\", field=\"next_steps\") 查看清单，只派 open 的条目",
		strings.Join(missing, ", "), openList)
}

// reuseDedupeDispatch returns the earlier dispatch's result or handle when the
// same caller already sent this logical task to the same Team. A completed
// success reuses its answer and an in-flight duplicate gets the handle instead
// of a second turn; a failed task is not reused because retrying it is the
// legitimate second dispatch.
func (t *TeamTool) reuseDedupeDispatch(ctx context.Context, teamID, key string) *types.ToolResult {
	if t == nil || t.tasks == nil || key == "" {
		return nil
	}
	identity := spawnIdentityFromContext(ctx)
	if identity == nil {
		return nil
	}
	callerSession := strings.TrimSpace(identity.req.TeamSessionID)
	flowSession := strings.TrimSpace(identity.req.FlowSessionID)
	if callerSession == "" {
		return nil
	}
	tasks, err := t.tasks.List(ctx)
	if err != nil {
		return nil
	}
	for _, task := range tasks {
		if task.ToolName != TeamRunToolName {
			continue
		}
		if keyValue, _ := task.Arguments["dedupe_key"].(string); keyValue != key {
			continue
		}
		if taskTeam, _ := task.Arguments["team_id"].(string); taskTeam != teamID {
			continue
		}
		if flowSession != "" && task.FlowSessionID != "" && task.FlowSessionID != flowSession {
			continue
		}
		if !dispatchedByTask(task, callerSession) {
			continue
		}
		switch task.Status {
		case types.ToolTaskCompleted:
			if task.Result != nil && task.Result.Success {
				return &types.ToolResult{
					Success: true,
					Content: fmt.Sprintf(
						"同一调用此前已完成（dedupe_key=%q，handle=%s），直接复用它的结论、未重复执行：\n\n%s",
						key, task.ID, task.Result.Content),
					Metadata: map[string]any{"reused": true, "dedupe_key": key, "task_id": task.ID},
				}
			}
		case types.ToolTaskQueued, types.ToolTaskRunning:
			return &types.ToolResult{
				Success: true,
				Content: fmt.Sprintf(
					"同一调用（dedupe_key=%q）还在进行中（handle=%s），不要重复派发；等它的结果回流再继续。",
					key, task.ID),
				Metadata: map[string]any{"duplicate": true, "dedupe_key": key, "task_id": task.ID},
			}
		}
	}
	return nil
}

func dispatchedByTask(task types.ToolTask, callerSession string) bool {
	raw, _ := task.Arguments["dispatched_by"].(map[string]any)
	if raw == nil {
		return false
	}
	id, _ := raw["team_session_id"].(string)
	return id != "" && id == callerSession
}

// resolveContinuation asks the Flow runtime which existing task_key a
// continue_of reference names. Only the runtime holds the session's task tree,
// and only its answer can reopen the same instance.
func (t *TeamTool) resolveContinuation(ctx context.Context, teamID, reference string) (string, error) {
	if t == nil || t.continuation == nil {
		return "", fmt.Errorf("continue_of is not available: this engine has no task continuation resolver")
	}
	identity := spawnIdentityFromContext(ctx)
	if identity == nil || strings.TrimSpace(identity.req.FlowSessionID) == "" || strings.TrimSpace(identity.req.TeamSessionID) == "" {
		return "", fmt.Errorf("continue_of requires a caller instance inside a flow session")
	}
	resolved, err := t.continuation.ResolveTaskContinuation(ctx, types.TaskContinuationSpec{
		FlowSessionID:   identity.req.FlowSessionID,
		CallerSessionID: identity.req.TeamSessionID,
		TeamID:          teamID,
		Reference:       reference,
	})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(resolved) == "" {
		return "", fmt.Errorf("continue_of %q did not resolve to a task_key", reference)
	}
	return resolved, nil
}

// executeRunTask is the body of the durable task: it runs the Team and turns
// its outcome into the tool result the caller will see.
func (t *TeamTool) executeRunTask(ctx context.Context, args map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.runner == nil {
		return teamError("Team tool is not configured"), nil
	}
	rawDispatchedBy, _ := args["dispatched_by"].(map[string]any)
	spec := types.TeamCallSpec{
		FlowSessionID:  stringParam(args, "flow_session_id"),
		CallerTeam:     stringParam(args, "caller_team"),
		TeamID:         stringParam(args, "team_id"),
		CallID:         stringParam(args, "call_id"),
		AgentTurnID:    stringParam(args, "agent_turn_id"),
		TaskKey:        stringParam(args, "task_key"),
		DispatchedAt:   timeFromArgs(args, "dispatched_at"),
		RecordSince:    timeFromArgs(args, "record_since"),
		DispatchedBy:   dispatchedByFromArguments(rawDispatchedBy),
		Item:           args["item"],
		DispatchParams: stringMapParam(args, "params"),
		Records:        stringListParam(args, "records"),
		TodoRefs:       stringListParam(args, "todo_refs"),
		DedupeKey:      stringParam(args, "dedupe_key"),
		// This executor is the durable TeamRun task: unlike the inline path in
		// TeamTool.Execute, it may wait for an active-instance slot.
		DurableTask: true,
	}
	if spec.TeamID == "" {
		return teamError("Team call is missing team_id"), nil
	}
	outcome, err := t.runner.RunTeam(ctx, spec)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return teamOutcomeResult(spec.TeamID, outcome), nil
}

// teamOutcomeResult returns the Team's answer as text.
//
// A subagent tool's result is the subagent's final message, not a status
// envelope. Wrapping it in {"status":...,"reply":...} made the model read a
// finished answer as a task state and keep dispatching ("wait for the result",
// "get the final conclusion") — six calls for one question in one session.
func teamOutcomeResult(teamID string, outcome types.TeamCallOutcome) *types.ToolResult {
	content := strings.TrimSpace(outcome.Reply)
	switch {
	case outcome.Error != "" && content != "":
		// A failed call does not erase the calls that already succeeded: the
		// caller needs to know what is already done (a committed change, a PR)
		// so it neither reports nothing landed nor dispatches the work again.
		content = fmt.Sprintf("%s could not complete the task: %s\n\nWhat it completed before failing:\n%s",
			teamID, outcome.Error, content)
	case outcome.Error != "":
		content = fmt.Sprintf("%s could not complete the task: %s", teamID, outcome.Error)
	case content == "":
		content = fmt.Sprintf("%s finished without a written answer.", teamID)
	}
	if outcome.Status == "dispatched" && outcome.Error == "" {
		// The callee's own round answered, but the work it handed downstream is
		// still running. A receipt worded like an answer gets relayed as one.
		content += "\n\n(dispatched: downstream work is still in flight; the conclusion will arrive later as a message — do not relay this as the final answer.)"
	}
	// Record names stay visible as a short footer: a caller quoting its evidence
	// reads them, while the body remains an answer.
	if len(outcome.Records) > 0 {
		content += fmt.Sprintf("\n\n(records: %s)", strings.Join(outcome.Records, ", "))
	}
	// The handle is the one thing a caller must keep to continue the same task
	// later: the tool result is the only place it is handed over.
	if outcome.TaskKey != "" || outcome.TeamSessionID != "" {
		content += fmt.Sprintf("\n\n(handle: task_key=%s team_session_id=%s", outcome.TaskKey, outcome.TeamSessionID)
		if outcome.Reopened {
			content += " reopened=true"
		}
		content += ")"
	}
	content = truncateTeamOutcomeContent(content)
	metadata := map[string]any{"status": outcome.Status, "team_id": teamID}
	if outcome.TaskKey != "" {
		metadata["task_key"] = outcome.TaskKey
	}
	if outcome.TeamSessionID != "" {
		metadata["team_session_id"] = outcome.TeamSessionID
	}
	if outcome.Reopened {
		metadata["reopened"] = true
	}
	if outcome.Quiet {
		metadata["quiet"] = true
	}
	// The record names travel as structured metadata as well as the footer:
	// the footer is bounded by the truncation above and is not a contract,
	// while durable result callbacks read the names to settle caller state.
	if len(outcome.Records) > 0 {
		metadata["records"] = outcome.Records
	}
	return &types.ToolResult{
		Success:  outcome.Error == "",
		Content:  content,
		Error:    outcome.Error,
		Metadata: metadata,
	}
}

// teamOutcomeContentLimit bounds the text a Team call hands back to its caller:
// a failed call appends every completed call's reply, and an unbounded one put
// tens of kilobytes of command output into a single turn event. The head and
// the tail are kept — the failure sentence is at the front, the handle footer
// at the end — with the middle dropped and counted.
const teamOutcomeContentLimit = 4096

func truncateTeamOutcomeContent(text string) string {
	runes := []rune(text)
	if len(runes) <= teamOutcomeContentLimit {
		return text
	}
	head := teamOutcomeContentLimit * 3 / 4
	tail := teamOutcomeContentLimit - head
	omitted := len(runes) - teamOutcomeContentLimit
	return string(runes[:head]) + fmt.Sprintf("\n… (%d chars omitted) …\n", omitted) + string(runes[len(runes)-tail:])
}

// teamCallSpecFromContext fills the caller coordinates from the turn's identity.
func teamCallSpecFromContext(ctx context.Context, teamID string, item any) types.TeamCallSpec {
	spec := types.TeamCallSpec{TeamID: teamID, Item: item}
	if identity := spawnIdentityFromContext(ctx); identity != nil {
		spec.FlowSessionID = identity.req.FlowSessionID
		spec.CallerTeam = identity.req.TeamID
		spec.CallID = identity.req.CallID
		spec.AgentTurnID = identity.req.AgentTurnID
		if identity.req.TeamSessionID != "" {
			spec.DispatchedBy = &types.TeamSessionRef{
				TeamSessionID: identity.req.TeamSessionID,
				CallID:        identity.req.CallID,
				AgentTurnID:   identity.req.AgentTurnID,
			}
		}
	}
	return spec
}

// teamRunArguments builds the durable task's arguments.
//
// It stamps the callee's lifecycle, because the execution queue needs it to
// decide what "two tasks for the same Team" means: two instances (isolated,
// addressed by task_key) or one (shared, so the second task waits). The queue
// runs in this package and cannot read the Flow configuration itself, and
// inferring the lifecycle from "is task_key set" is what made two dispatches to
// one shared Team run at once and collide on the single slot behind them.
func (t *TeamTool) teamRunArguments(ctx context.Context, spec types.TeamCallSpec) map[string]any {
	args := teamRunArguments(spec)
	if lifecycle := t.lifecycleOf(ctx, spec); lifecycle != "" {
		args["lifecycle"] = lifecycle
	}
	return args
}

// lifecycleOf reads the callee's lifecycle from the caller's view of the Flow.
// An unknown answer stays empty: the queue then treats the target as shared,
// which serializes rather than running two tasks that may collide.
func (t *TeamTool) lifecycleOf(ctx context.Context, spec types.TeamCallSpec) string {
	if t == nil || t.catalog == nil {
		return ""
	}
	entries, err := t.catalog.ListTeams(ctx, types.TeamCatalogSpec{
		FlowSessionID: spec.FlowSessionID,
		CallerTeam:    spec.CallerTeam,
	})
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.TeamID == spec.TeamID {
			return entry.Lifecycle
		}
	}
	return ""
}

func teamRunArguments(spec types.TeamCallSpec) map[string]any {
	arguments := map[string]any{
		"flow_session_id": spec.FlowSessionID,
		"caller_team":     spec.CallerTeam,
		"team_id":         spec.TeamID,
		"call_id":         spec.CallID,
		"agent_turn_id":   spec.AgentTurnID,
		"task_key":        spec.TaskKey,
		"item":            spec.Item,
	}
	if len(spec.DispatchParams) > 0 {
		arguments["params"] = spec.DispatchParams
	}
	if len(spec.Records) > 0 {
		arguments["records"] = spec.Records
	}
	if len(spec.TodoRefs) > 0 {
		arguments["todo_refs"] = spec.TodoRefs
	}
	if spec.DedupeKey != "" {
		arguments["dedupe_key"] = spec.DedupeKey
	}
	if spec.DispatchedBy != nil {
		arguments["dispatched_by"] = map[string]any{
			"team_session_id": spec.DispatchedBy.TeamSessionID,
			"call_id":         spec.DispatchedBy.CallID,
			"agent_turn_id":   spec.DispatchedBy.AgentTurnID,
			"tool_call_id":    spec.DispatchedBy.ToolCallID,
		}
	}
	if !spec.DispatchedAt.IsZero() {
		arguments["dispatched_at"] = spec.DispatchedAt.UTC().Format(time.RFC3339Nano)
	}
	if !spec.RecordSince.IsZero() {
		arguments["record_since"] = spec.RecordSince.UTC().Format(time.RFC3339Nano)
	}
	return arguments
}

// timeFromArgs reads a timestamp that survived the JSON round trip through the
// task store. An unreadable value reads as zero so the callee falls back to
// starting now, which keeps a corrupt task from widening the record window.
func timeFromArgs(args map[string]any, key string) time.Time {
	raw, ok := args[key].(string)
	if !ok || raw == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

// dispatchedByFromArguments rebuilds the caller reference persisted with a
// durable TeamRun task. Values arrive as float64/string after the JSON round
// trip through the task store.
func dispatchedByFromArguments(raw map[string]any) *types.TeamSessionRef {
	if raw == nil {
		return nil
	}
	ref := &types.TeamSessionRef{
		TeamSessionID: stringFromArgs(raw, "team_session_id"),
		CallID:        stringFromArgs(raw, "call_id"),
		AgentTurnID:   stringFromArgs(raw, "agent_turn_id"),
		ToolCallID:    stringFromArgs(raw, "tool_call_id"),
	}
	if ref.TeamSessionID == "" {
		return nil
	}
	return ref
}

func teamTaskID(spec types.TeamCallSpec) string {
	base := spec.AgentTurnID
	if base == "" {
		base = spec.FlowSessionID
	}
	if base == "" {
		base = "team"
	}
	return fmt.Sprintf("%s:team:%s:%d", base, spec.TeamID, spawnTurnSeq.Add(1))
}

func containsTeam(teams []string, target string) bool {
	for _, team := range teams {
		if team == target {
			return true
		}
	}
	return false
}

func teamError(message string) *types.ToolResult {
	return &types.ToolResult{Success: false, Error: message}
}

// TeamTaskDispatcher routes the internal TeamRun task name to the Team tool and
// forwards everything else unchanged.
//
// TeamRun is never registered in the Tool registry, so models cannot invoke it;
// only a durable task created by TeamTool reaches this path.
type TeamTaskDispatcher struct {
	team *TeamTool
	base ToolExecutor
}

func NewTeamTaskDispatcher(team *TeamTool, base ToolExecutor) *TeamTaskDispatcher {
	return &TeamTaskDispatcher{team: team, base: base}
}

func (d *TeamTaskDispatcher) Execute(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	if d != nil && name == TeamRunToolName {
		if d.team == nil {
			return teamError("Team tool is not configured"), nil
		}
		return d.team.executeRunTask(ctx, args)
	}
	if d == nil || d.base == nil {
		return &types.ToolResult{Success: false, Error: "tool executor is not configured"}, nil
	}
	return d.base.Execute(ctx, name, args)
}

// ExecutionSpec keeps the async executor's restart classification working for
// tasks routed through the dispatcher.
func (d *TeamTaskDispatcher) ExecutionSpec(name string) types.ToolExecutionSpec {
	if name == TeamRunToolName {
		return types.ToolExecutionSpec{Class: types.ToolSerial, RestartSafe: false}
	}
	if d != nil && d.base != nil {
		if inspector, ok := d.base.(toolExecutionInspector); ok {
			return inspector.ExecutionSpec(name)
		}
	}
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

// TeamSessionToolName is the tool a model calls to read the tasks it dispatched.
//
// It is the read side of the routing table: the model keeps a task_key (not a
// session id), and the engine answers what happened to that task. Keeping the
// lookup here is what lets a restarted or compacted conversation continue a
// task without replaying its own history.
const TeamSessionToolName = "TeamSession"

// TeamSessionTool answers status/list/close requests about dispatched tasks.
type TeamSessionTool struct {
	catalog types.TaskCatalog
	closer  types.TaskCloser
}

func NewTeamSessionTool(catalog types.TaskCatalog) *TeamSessionTool {
	return &TeamSessionTool{catalog: catalog}
}

// SetCatalog wires the flow runtime after it exists.
func (t *TeamSessionTool) SetCatalog(catalog types.TaskCatalog) {
	if t == nil {
		return
	}
	t.catalog = catalog
}

// SetCloser wires the soft-close path (same runtime, separate interface: the
// read side stays usable without it).
func (t *TeamSessionTool) SetCloser(closer types.TaskCloser) {
	if t == nil {
		return
	}
	t.closer = closer
}

func (t *TeamSessionTool) Name() string { return TeamSessionToolName }

func (t *TeamSessionTool) Description() string {
	return "Read or close the tasks you dispatched: status of one task by task_key, the list of " +
		"all tasks this Team instance dispatched, or a soft close (records and transcript are kept; " +
		"dispatching the same task_key again reopens it)."
}

func (t *TeamSessionTool) Parameters() map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"status", "list", "tree", "close"},
			"description": "status: one task by task_key; list: every task this instance dispatched; tree: the same tasks grouped by task context; close: soft-close a task and its sub-tasks",
		},
		"task_key": map[string]any{
			"type":        "string",
			"description": "Business key of the task (required for action=status|close)",
		},
	}
}

func (t *TeamSessionTool) NeedsApproval() bool { return false }

func (t *TeamSessionTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.catalog == nil {
		return teamError("TeamSession is not configured"), nil
	}
	identity := spawnIdentityFromContext(ctx)
	if identity == nil {
		return teamError("TeamSession is only available inside an Agent execution context"), nil
	}
	spec := types.TaskCatalogSpec{
		FlowSessionID:       identity.req.FlowSessionID,
		CallerTeamSessionID: identity.req.TeamSessionID,
	}
	if spec.CallerTeamSessionID == "" {
		return teamError("TeamSession requires the calling Team instance"), nil
	}

	switch action := strings.TrimSpace(stringParam(params, "action")); action {
	case "status":
		taskKey := strings.TrimSpace(stringParam(params, "task_key"))
		if taskKey == "" {
			return teamError("TeamSession(action=status) requires task_key"), nil
		}
		info, err := t.catalog.GetTask(ctx, spec, taskKey)
		if err != nil {
			return teamError(err.Error()), nil
		}
		return taskJSON(info)
	case "list":
		infos, err := t.catalog.ListTasks(ctx, spec)
		if err != nil {
			return teamError(err.Error()), nil
		}
		if infos == nil {
			infos = []types.TaskInfo{}
		}
		return taskJSON(infos)
	case "tree":
		trees, err := t.catalog.ListTaskTrees(ctx, spec)
		if err != nil {
			return teamError(err.Error()), nil
		}
		if trees == nil {
			trees = []types.TaskTree{}
		}
		return taskJSON(trees)
	case "close":
		if t.closer == nil {
			return teamError("TeamSession(close) is not configured"), nil
		}
		taskKey := strings.TrimSpace(stringParam(params, "task_key"))
		if taskKey == "" {
			return teamError("TeamSession(action=close) requires task_key"), nil
		}
		info, err := t.closer.CloseTask(ctx, spec, taskKey)
		if err != nil {
			return teamError(err.Error()), nil
		}
		return taskJSON(info)
	case "":
		return teamError("TeamSession requires action=status|list|close"), nil
	default:
		return teamError(fmt.Sprintf("unknown TeamSession action %q (use status, list or close)", action)), nil
	}
}

func taskJSON(value any) (*types.ToolResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return teamError(fmt.Sprintf("encode tasks: %v", err)), nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

// ListTeamsToolName is the tool a model calls to discover which Teams it may
// hand work to.
//
// It is the "tool search" half of collaboration: the reach is decided by the
// Flow, and this exposes it as a catalog the model can read — what each Team is
// for, what it can read, what it produces — instead of a list baked into a
// prompt that goes stale as soon as the Flow changes.
const ListTeamsToolName = "ListTeams"

// ListTeamsTool reads the caller's view of the Flow graph.
type ListTeamsTool struct {
	catalog types.TeamCatalog
}

func NewListTeamsTool(catalog types.TeamCatalog) *ListTeamsTool {
	return &ListTeamsTool{catalog: catalog}
}

// SetCatalog wires the flow runtime after it exists.
func (t *ListTeamsTool) SetCatalog(catalog types.TeamCatalog) {
	if t == nil {
		return
	}
	t.catalog = catalog
}

func (t *ListTeamsTool) Name() string { return ListTeamsToolName }

func (t *ListTeamsTool) Description() string {
	return "List the Teams you may hand work to, with what each is for, what it can read, " +
		"what record it produces and what the record's fields mean. Optional: the Team tool's subagent_type enum already " +
		"lists the target names; call this when you need to compare responsibilities before choosing."
}

func (t *ListTeamsTool) Parameters() map[string]any {
	return map[string]any{}
}

func (t *ListTeamsTool) NeedsApproval() bool { return false }

func (t *ListTeamsTool) Execute(ctx context.Context, _ map[string]any) (*types.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.catalog == nil {
		return teamError("ListTeams is not configured"), nil
	}
	spec := types.TeamCatalogSpec{}
	if identity := spawnIdentityFromContext(ctx); identity != nil {
		spec.FlowSessionID = identity.req.FlowSessionID
		spec.CallerTeam = identity.req.TeamID
	}
	entries, err := t.catalog.ListTeams(ctx, spec)
	if err != nil {
		return teamError(err.Error()), nil
	}
	content, _ := json.Marshal(entries)
	return &types.ToolResult{
		Success:  true,
		Content:  string(content),
		Metadata: map[string]any{"teams": len(entries)},
	}, nil
}

// stringMapParam reads a string map parameter. Scalars are taken as their text
// and containers are skipped: every consumer (${dispatch.<key>}, the prompt
// list) is a string template, so only text values mean anything there.
func stringMapParam(params map[string]any, key string) map[string]string {
	raw, _ := params[key].(map[string]any)
	if len(raw) == 0 {
		// Arguments built in-process carry the typed map; the durable store
		// replays them as decoded JSON. Both shapes arrive here.
		if typed, ok := params[key].(map[string]string); ok && len(typed) > 0 {
			out := make(map[string]string, len(typed))
			for name, value := range typed {
				out[name] = value
			}
			return out
		}
		return nil
	}
	out := make(map[string]string, len(raw))
	for name, value := range raw {
		switch typed := value.(type) {
		case string:
			out[name] = typed
		case float64, bool, int, int64:
			out[name] = fmt.Sprintf("%v", typed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// stringListParam reads a list-of-strings parameter. Values arrive as []string
// for in-process arguments and []any after the JSON round trip through the
// durable task store.
func stringListParam(params map[string]any, key string) []string {
	var values []any
	switch raw := params[key].(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, value := range raw {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		values = raw
	default:
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		text, ok := value.(string)
		if !ok {
			continue
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
