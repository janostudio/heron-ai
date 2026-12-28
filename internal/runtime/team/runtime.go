package team

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/runtime/call"
	"github.com/heron-ai/heron-engine/internal/skill"
	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Runtime executes the calls of one TeamTurn. It deliberately keeps the
// first implementation small: dependencies are all-of, calls without
// dependencies run in parallel, and Team output is promoted explicitly.
type Runtime struct {
	executors *call.Registry
	// definitions is the store, not the agent map: an Agent may create new
	// definitions mid-conversation, and Run resolves agent ids from a
	// snapshot taken at the top of the Run so a change lands on the next
	// TeamTurn without a restart. Holding the map itself would pin this
	// Runtime to the tree that existed at build time.
	definitions *types.DefinitionStore
	states      *state.Store
	knowledge   *knowledge.KnowledgePointer
	skills      *skill.SkillInjector
	ruleLoader  func(ctx context.Context, path string) (string, error)
	sessions    storage.SessionWriter
}

// NewRuntime builds a Team runtime over a defining store. The store may be
// nil, in which case every Run sees no agent definitions and agent calls fail
// with the usual "agent definition %q not found".
func NewRuntime(executors *call.Registry, definitions *types.DefinitionStore) *Runtime {
	return &Runtime{executors: executors, definitions: definitions}
}

// SetStateStore wires the optional Team/Agent state extension without
// making state a hard dependency of the core Team scheduler.
func (r *Runtime) SetStateStore(store *state.Store) {
	r.states = store
}

// SetKnowledgePointer wires the optional long-term Knowledge extension.
//
// It is a *pointer*, not an injector: knowledge is found by the agent with
// Grep/Glob/Read against the paths this names, so what the Team scheduler
// contributes is a fixed block of locations and a directive to search them —
// never per-entry content. See internal/knowledge/pointer.go for why that is
// the whole prompt-time surface, and internal/tool/path_scope.go for what
// makes the named locations safe to hand out.
func (r *Runtime) SetKnowledgePointer(pointer *knowledge.KnowledgePointer) {
	r.knowledge = pointer
}

// SetSkillInjector wires the optional reusable prompt/tool bundle extension.
// Skills remain an Agent concern; TeamRuntime only resolves them at the
// call boundary.
func (r *Runtime) SetSkillInjector(injector *skill.SkillInjector) {
	r.skills = injector
}

// SetRuleLoader wires a loader that resolves a rule's body from its source
// path on demand, so rule bodies are not read into memory at load time.
func (r *Runtime) SetRuleLoader(loader func(ctx context.Context, path string) (string, error)) {
	r.ruleLoader = loader
}

func (r *Runtime) SetSessionWriter(writer storage.SessionWriter) {
	r.sessions = writer
}

// SetAgentStateLocks is retained for API compatibility. Since design doc 26
// the turn lock has been removed: same-agent instances run concurrently and
// their shared state is protected by the agent-level CRUD lock inside the
// state Store (wired via SetStateStore's store, not here).
func (r *Runtime) SetAgentStateLocks(locks *agentstore.AgentStateLocks) {}

func (r *Runtime) Run(ctx context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	result := types.TeamTurnResult{
		Turn:        req.TeamTurn,
		CallResults: make(map[string]types.CallResult),
	}
	if r.executors == nil {
		result.Error = "call executor registry is nil"
		result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
		return result, fmt.Errorf("%s", result.Error)
	}
	if err := req.Team.Validate(); err != nil {
		result.Error = err.Error()
		result.Next = &types.Route{Action: types.NextFail, Reason: result.Error}
		return result, err
	}

	// One TeamTurn resolves against exactly one definitions tree. The
	// snapshot is taken here, before the scheduler starts any call goroutine,
	// and the local map is the only thing those goroutines read. Taking it
	// inside the goroutine would both race with a concurrent Swap and let a
	// single TeamTurn resolve calls against two different generations.
	var agents map[string]types.AgentConfig
	var rules map[string]types.RuleItem
	var skills map[string]types.Skill
	if snapshot := r.definitions.Snapshot(); snapshot != nil {
		agents = snapshot.Agents
		rules = snapshot.Rules
		skills = snapshot.Skills
	}

	var teamState types.StateSnapshot
	states := r.states
	if states != nil && req.Team.State.Enabled {
		states = states.ForConfig(req.Team.State)
	}
	if states != nil && req.Team.State.Enabled {
		loaded, err := states.LoadTeam(ctx, req.FlowSession.ID, req.Team.ID)
		if err != nil {
			result.Error = err.Error()
			result.Next = &types.Route{Action: types.NextCoordinate, Reason: err.Error()}
			return result, err
		}
		teamState = loaded
	}

	remaining := make(map[string]types.Call, len(req.Team.Calls))
	for name, configured := range req.Team.Calls {
		remaining[name] = configured
	}

	completed := make(map[string]bool, len(req.Team.Calls))
	var allRecords []types.SharedRecord
	var allReply []string
	teamCalls := 0
	// Kept only to explain a tripped Call backstop: "exceeded max calls: 100"
	// without the Team and the names is not actionable.
	var executedCalls []string
	limits := req.Limits.WithDefaults()

	// A resumed TeamTurn may already contain completed sibling Calls. They
	// are inputs to the Team, not work to be executed again.
	for name, callResult := range req.ResumeResults {
		if _, ok := remaining[name]; !ok {
			continue
		}
		result.CallResults[name] = callResult
		delete(remaining, name)
		completed[name] = callResult.Status == types.TurnCompleted
		allRecords = append(allRecords, callResult.Records...)
		if strings.TrimSpace(callResult.Reply) != "" {
			allReply = append(allReply, callResult.Reply)
		}
		addUsage(&result.Usage, callResult.Usage)
	}
	for _, name := range req.ResumeCompletedCalls {
		if _, ok := remaining[name]; !ok {
			continue
		}
		delete(remaining, name)
		completed[name] = true
	}

	// Spawned child insertion (design 21 §4.4): from here the run state owns
	// the scheduling sets, so Spawn(wait=false, deliver=downstream) inside a
	// parent call can append synthetic calls under the run mutex while the
	// scheduler loop waits for running calls.
	state := newRunState(remaining, completed)
	defer state.close()
	ctx = agentstore.WithChildInserter(ctx, state)

	// Calls start as soon as their dependencies are satisfied and a parallel
	// slot is free: the loop waits for any one completion instead of the whole
	// ready set, so a slow call does not hold back calls that depend only on
	// its faster siblings.
	type callOutcome struct {
		name   string
		result types.CallResult
		err    error
	}
	type pendingToolTaskEntry struct {
		name string
		task types.PendingToolTask
	}
	outcomes := make(chan callOutcome, limits.MaxParallel)
	inFlight := make(map[string]bool)
	resumePending := req.ResumeCallID != ""
	turnStartedAt := time.Now()
	waits := make(map[string]callWait)

	stopScheduling := false
	var (
		infraErr      error
		fatalCallName string
		fatalCallErr  string

		hasWaitingInput    bool
		hasWaitingTool     bool
		hasWaitingApproval bool
		waitingInputs      []callOutcome
		waitingToolTasks   []pendingToolTaskEntry
	)

	apply := func(outcome callOutcome) {
		name := outcome.name
		callResult := outcome.result
		result.CallResults[name] = callResult
		if callResult.Status == types.TurnCompleted {
			state.complete(name)
		}
		allRecords = append(allRecords, callResult.Records...)
		if strings.TrimSpace(callResult.Reply) != "" {
			allReply = append(allReply, callResult.Reply)
		}
		addUsage(&result.Usage, callResult.Usage)

		if outcome.err != nil {
			if infraErr == nil {
				infraErr = outcome.err
			}
			stopScheduling = true
			return
		}
		switch callResult.Status {
		case types.TurnWaitingInput:
			hasWaitingInput = true
			waitingInputs = append(waitingInputs, outcome)
			stopScheduling = true
		case types.TurnWaitingTool:
			hasWaitingTool = true
			waitingToolTasks = append(waitingToolTasks, pendingToolTaskEntry{
				name: name,
				task: pendingToolTaskForCall(req, name, callResult),
			})
			stopScheduling = true
		case types.TurnWaitingApproval:
			hasWaitingApproval = true
			if callResult.PendingApproval != nil {
				result.PendingApprovals = append(result.PendingApprovals, *callResult.PendingApproval)
			}
			stopScheduling = true
		case types.TurnCompleted:
		default:
			if callAllowsFailure(req.Team, name) {
				// The call's record still carries its verdict; the turn goes
				// on so work the earlier calls already produced is not
				// reported as a failed Team turn.
				state.complete(name)
				allReply = append(allReply, fmt.Sprintf("%s failed: %s", name, callResult.Error))
				logging.Warn("team call failed but is allowed to", map[string]any{
					"flow_session_id": req.FlowSession.ID,
					"team_id":         req.Team.ID,
					"team_turn_id":    req.TeamTurn.ID,
					"call_id":         name,
					"error":           callResult.Error,
				})
				return
			}
			if fatalCallName == "" || name < fatalCallName {
				fatalCallName = name
				fatalCallErr = callResult.Error
			}
			stopScheduling = true
		}
	}

	for {
		if err := contextErr(ctx); err != nil {
			result.Error = err.Error()
			result.Next = &types.Route{Action: types.NextFail, Reason: result.Error}
			return result, err
		}
		if !stopScheduling {
			var ready map[string]types.Call
			if resumePending {
				resumeCall, ok := state.call(req.ResumeCallID)
				if !ok {
					return result, fmt.Errorf("resume call %q not found in Team %q", req.ResumeCallID, req.Team.ID)
				}
				ready = map[string]types.Call{resumeCall.ID: resumeCall}
				resumePending = false
			} else {
				ready = state.readyCalls()
			}
			names := make([]string, 0, len(ready))
			for name := range ready {
				if inFlight[name] {
					continue
				}
				names = append(names, name)
			}
			sort.Strings(names)
			if slots := limits.MaxParallel - len(inFlight); slots <= 0 {
				names = nil
			} else if len(names) > slots {
				names = names[:slots]
			}
			if len(names) == 0 && len(inFlight) == 0 && state.hasRemaining() {
				result.Error = "team call dependency graph cannot make progress"
				result.Next = &types.Route{Action: types.NextFail, Reason: result.Error}
				logging.Error("team call dependency graph cannot make progress", map[string]any{
					"flow_session_id": req.FlowSession.ID,
					"team_id":         req.Team.ID,
					"team_turn_id":    req.TeamTurn.ID,
					"error":           result.Error,
				})
				return result, fmt.Errorf("%s", result.Error)
			}
			if len(names) > 0 {
				// Per-TeamTurn count. Exceeding it is not a failure: the Team
				// routes NextCoordinate so its activator decides whether to
				// continue, and the caller sees the reason in result.Error.
				if teamCalls+len(names) > limits.MaxCallsPerTeamTurn {
					result.Error = fmt.Sprintf(
						"team turn exceeded max calls: %d (team %q already ran %d: %s; this pass wanted %d more)",
						limits.MaxCallsPerTeamTurn, req.Team.ID, teamCalls,
						summarizeCallNames(executedCalls, 8), len(names))
					result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
					return result, fmt.Errorf("%s", result.Error)
				}
				executedCalls = append(executedCalls, names...)
				teamCalls += len(names)
				for _, name := range names {
					configured := ready[name]
					inFlight[name] = true
					wait := waits[name]
					delete(waits, name)
					wait.WaitedMs = time.Since(turnStartedAt).Milliseconds()
					if wait.Reason == "" && wait.WaitedMs < 50 {
						wait = callWait{}
					}
					if wait.Reason != "" {
						logging.Info("team call scheduled", map[string]any{
							"flow_session_id": req.FlowSession.ID,
							"team_id":         req.Team.ID,
							"team_turn_id":    req.TeamTurn.ID,
							"call_id":         name,
							"wait_reason":     wait.Reason,
							"blocked_by":      wait.BlockedBy,
							"waited_ms":       wait.WaitedMs,
						})
					}
					// A call reads the results settled before it starts. The
					// copy keeps that view stable while sibling calls finish
					// and the loop writes new results into result.CallResults.
					previous := make(map[string]types.CallResult, len(result.CallResults))
					for callName, callResult := range result.CallResults {
						previous[callName] = callResult
					}
					go func(name string, configured types.Call, previous map[string]types.CallResult, wait callWait) {
						callResult, err := r.runCall(ctx, states, req, state, name, configured, previous, wait, agents, rules, skills)
						outcomes <- callOutcome{name: name, result: callResult, err: err}
					}(name, configured, previous, wait)
				}
			}
			waits = pendingWaits(state, inFlight)
		}
		if len(inFlight) == 0 {
			if stopScheduling || !state.hasRemaining() {
				break
			}
			continue
		}
		outcome := <-outcomes
		delete(inFlight, outcome.name)
		apply(outcome)
	}

	if infraErr != nil {
		result.Error = infraErr.Error()
		result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
		result.Turn.StopReason = types.StopFailed
		keepCompletedWork(&result, req, state, allRecords, allReply)
		logging.ErrorUnlessCancelled(infraErr, "team batch failed", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.Team.ID,
			"team_turn_id":    req.TeamTurn.ID,
		})
		return result, infraErr
	}
	if fatalCallName != "" {
		result.Error = fmt.Sprintf("call %q failed: %s", fatalCallName, fatalCallErr)
		result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
		result.Turn.StopReason = types.StopFailed
		keepCompletedWork(&result, req, state, allRecords, allReply)
		logging.Error("team call failed", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.Team.ID,
			"team_turn_id":    req.TeamTurn.ID,
			"call_id":         fatalCallName,
			"error":           result.Error,
		})
		return result, fmt.Errorf("%s", result.Error)
	}
	if hasWaitingTool || hasWaitingInput || hasWaitingApproval {
		// The waiting calls now represent this TeamTurn. Keep all pending
		// calls together so Flow.Resume can wait for and resume them as one
		// aggregate rather than selecting one event. Waiting is not a way to
		// end: the turn finished (end_turn) and is held open by whoever it
		// waits for.
		result.Turn.StopReason = types.StopEndTurn
		if hasWaitingTool {
			sort.SliceStable(waitingToolTasks, func(i, j int) bool {
				return waitingToolTasks[i].name < waitingToolTasks[j].name
			})
			for _, entry := range waitingToolTasks {
				result.PendingToolTasks = append(result.PendingToolTasks, entry.task)
			}
		}
		switch {
		case hasWaitingApproval:
			result.Turn.Awaiting = types.AwaitingApproval
			result.Next = &types.Route{Action: types.NextWaitApproval, Reason: "one or more Agent Tool calls require approval"}
		case hasWaitingTool:
			result.Turn.Awaiting = types.AwaitingTool
			result.Next = &types.Route{Action: types.NextWaitTool, Reason: "one or more Agent Tool tasks are still running"}
		case hasWaitingInput:
			result.Turn.Awaiting = types.AwaitingUser
			sort.SliceStable(waitingInputs, func(i, j int) bool {
				return waitingInputs[i].name < waitingInputs[j].name
			})
			result.Next = waitingInputs[0].result.Next
		}
		result.Reply = strings.Join(allReply, "\n\n")
		return result, nil
	}

	result.Records = selectTeamRecords(req.Team, result.CallResults, allRecords, state)
	result.Reply = strings.Join(allReply, "\n\n")
	result.Next = resolveNext(result.CallResults)
	result.Turn.StopReason = types.StopEndTurn
	result.Turn.RecordIDs = recordIDs(result.Records)
	if states != nil && req.Team.State.Enabled {
		// Only the structured ledger is recorded. next_steps used to receive the
		// whole Team reply, which turned a todo list into a log and made a
		// finished turn's answer look like an open task. The reply is already
		// in session.jsonl; the state keeps the record ids it refers to.
		teamState.RecordIDs = append(teamState.RecordIDs, result.Turn.RecordIDs...)
		if err := states.SaveTeam(ctx, teamState); err != nil {
			return result, err
		}
	}
	return result, nil
}

// keepCompletedWork keeps what the calls that already ran produced when a
// later call fails the turn. The failure still ends the turn as failed, but
// the caller has to see the finished work: a Team whose fix committed and
// opened a PR and whose only failing call was a follow-up gate reported
// "failed" with no reply and no records, and its caller re-dispatched work
// that was already done.
func keepCompletedWork(result *types.TeamTurnResult, req types.TeamTurnRequest, state *runState, allRecords []types.SharedRecord, allReply []string) {
	if strings.TrimSpace(result.Reply) == "" {
		result.Reply = strings.Join(allReply, "\n\n")
	}
	if len(result.Records) == 0 {
		result.Records = selectTeamRecords(req.Team, result.CallResults, allRecords, state)
	}
}

func sortedCallResultNames(results map[string]types.CallResult) []string {
	names := make([]string, 0, len(results))
	for name := range results {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// addUsage folds one call's token usage into the TeamTurn aggregate.
//
// TeamTurnResult.Usage is that aggregate: the sum of every
// CallResults[].Usage of the same TeamTurn, including synthetic spawn
// children, which the Run loop executes as ordinary calls of the turn. It is
// therefore NOT an independent measurement and must not be added to
// CallResults[].Usage — a consumer reads the team layer or the call layer,
// never both. The one usage a TeamTurn does not contain is the usage of a
// call that resumes in a later TeamTurn (an async tool task or an approval);
// that belongs to the turn that finishes it.
func addUsage(total *types.TokenUsage, usage types.TokenUsage) {
	if total == nil {
		return
	}
	total.PromptTokens += usage.PromptTokens
	total.CompletionTokens += usage.CompletionTokens
	total.ReasoningTokens += usage.ReasoningTokens
	total.TotalTokens += usage.TotalTokens
	total.PromptCacheHitTokens += usage.PromptCacheHitTokens
	total.PromptCacheMissTokens += usage.PromptCacheMissTokens
	total.CacheReadInputTokens += usage.CacheReadInputTokens
	total.CacheCreationInputTokens += usage.CacheCreationInputTokens
}

func pendingToolTaskForCall(req types.TeamTurnRequest, callID string, result types.CallResult) types.PendingToolTask {
	pending := types.PendingToolTask{
		CallID:       callID,
		CallTurnID:   result.CallTurnID,
		AgentTurnID:  result.CallTurnID,
		AgentID:      result.AgentID,
		TaskID:       result.TaskID,
		CheckpointID: result.CheckpointID,
		Status:       result.Status,
	}
	if result.Checkpoint != nil {
		if pending.CallTurnID == "" {
			pending.CallTurnID = result.Checkpoint.AgentTurnID
		}
		if pending.AgentTurnID == "" {
			pending.AgentTurnID = result.Checkpoint.AgentTurnID
		}
		pending.AgentID = result.Checkpoint.AgentID
	}
	if pending.CallTurnID == "" {
		pending.CallTurnID = fmt.Sprintf("%s:%s", req.TeamTurn.ID, callID)
	}
	if pending.AgentTurnID == "" {
		pending.AgentTurnID = pending.CallTurnID
	}
	return pending
}

// spawnEventPayload decorates one session event payload with the spawn
// identity of a synthetic call, mirroring the payload.spawn block the Spawn
// tool emits for inline children so event consumers see one shape.
func (r *Runtime) saveAgentState(
	ctx context.Context,
	states *state.Store,
	req types.TeamTurnRequest,
	configured types.Call,
	result types.CallResult,
) error {
	if configured.Type != types.CallAgent || states == nil {
		return nil
	}
	snapshot, err := states.LoadAgent(ctx, req.FlowSession.ID, req.Team.ID, configured.ID)
	if err != nil {
		return err
	}
	// Goal and the natural-language lists belong to the Agent: it sets its own
	// goal through the State tool, and it decides what is worth remembering.
	// The runtime only records the structured references, which cannot be
	// misread as a conclusion. `goal` used to be seeded from
	// configured.Responsibility, a value that never changes — so every later
	// turn inherited a goal describing the role instead of the task.
	snapshot.RecordIDs = append(snapshot.RecordIDs, recordIDs(result.Records)...)
	for _, operation := range result.WorkspaceOps {
		if operation.Path == "" {
			continue
		}
		snapshot.Workspace = append(snapshot.Workspace, types.StateWorkspaceRef{
			Path:     operation.Path,
			Revision: operation.Revision,
		})
	}
	return states.SaveAgent(ctx, snapshot)
}
