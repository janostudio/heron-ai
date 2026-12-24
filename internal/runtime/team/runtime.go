package team

import (
	"context"
	"fmt"
	"sort"
	"strings"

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
	rules       map[string]types.RuleItem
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

// SetRuleDefinitions wires the global rule definitions. Rules are rendered
// into the Agent prompt without becoming a second orchestration protocol.
func (r *Runtime) SetRuleDefinitions(rules map[string]types.RuleItem) {
	r.rules = rules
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
	// snapshot is taken here, before runBatch dispatches the call goroutines,
	// and the local map is the only thing those goroutines read. Taking it
	// inside the goroutine would both race with a concurrent Swap and let a
	// single batch resolve calls against two different generations.
	var agents map[string]types.AgentConfig
	if snapshot := r.definitions.Snapshot(); snapshot != nil {
		agents = snapshot.Agents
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
	// main loop is blocked in runBatch.
	state := newRunState(remaining, completed)
	defer state.close()
	ctx = agentstore.WithChildInserter(ctx, state)

	for state.hasRemaining() {
		if err := contextErr(ctx); err != nil {
			result.Error = err.Error()
			result.Next = &types.Route{Action: types.NextFail, Reason: result.Error}
			return result, err
		}

		ready := state.readyCalls()
		if req.ResumeCallID != "" {
			resumeCall, ok := state.call(req.ResumeCallID)
			if !ok {
				return result, fmt.Errorf("resume call %q not found in Team %q", req.ResumeCallID, req.Team.ID)
			}
			ready = map[string]types.Call{req.ResumeCallID: resumeCall}
		}
		ready = limitCalls(ready, limits.MaxParallel)
		if len(ready) == 0 {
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
		// Per-TeamTurn count. Exceeding it is not a failure: the Team routes
		// NextCoordinate so its activator decides whether to continue, and
		// the caller sees the reason in result.Error.
		if teamCalls+len(ready) > limits.MaxCallsPerTeamTurn {
			result.Error = fmt.Sprintf(
				"team turn exceeded max calls: %d (team %q already ran %d: %s; this batch wanted %d more)",
				limits.MaxCallsPerTeamTurn, req.Team.ID, teamCalls,
				summarizeCallNames(executedCalls, 8), len(ready))
			result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
			return result, fmt.Errorf("%s", result.Error)
		}
		for name := range ready {
			executedCalls = append(executedCalls, name)
		}
		teamCalls += len(ready)

		batchResults, err := r.runBatch(ctx, states, req, state, ready, result.CallResults, agents)
		if err != nil {
			for _, name := range sortedCallResultNames(batchResults) {
				callResult := batchResults[name]
				result.CallResults[name] = callResult
				allRecords = append(allRecords, callResult.Records...)
				if strings.TrimSpace(callResult.Reply) != "" {
					allReply = append(allReply, callResult.Reply)
				}
				addUsage(&result.Usage, callResult.Usage)
				if callResult.Status == types.TurnWaitingApproval && callResult.PendingApproval != nil {
					result.PendingApprovals = append(result.PendingApprovals, *callResult.PendingApproval)
				}
			}
			result.Error = err.Error()
			result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
			result.Turn.StopReason = types.StopFailed
			keepCompletedWork(&result, req, state, allRecords, allReply)
			logging.ErrorUnlessCancelled(err, "team batch failed", map[string]any{
				"flow_session_id": req.FlowSession.ID,
				"team_id":         req.Team.ID,
				"team_turn_id":    req.TeamTurn.ID,
			})
			return result, err
		}

		hasWaitingInput := false
		hasWaitingTool := false
		hasWaitingApproval := false
		var waitingInput *types.CallResult
		for _, name := range sortedCallResultNames(batchResults) {
			callResult := batchResults[name]
			result.CallResults[name] = callResult
			if callResult.Status == types.TurnCompleted {
				state.complete(name)
			}
			allRecords = append(allRecords, callResult.Records...)
			if strings.TrimSpace(callResult.Reply) != "" {
				allReply = append(allReply, callResult.Reply)
			}
			addUsage(&result.Usage, callResult.Usage)

			if callResult.Status == types.TurnWaitingInput {
				hasWaitingInput = true
				if waitingInput == nil {
					copy := callResult
					waitingInput = &copy
				}
				continue
			}
			if callResult.Status == types.TurnWaitingTool {
				hasWaitingTool = true
				result.PendingToolTasks = append(result.PendingToolTasks,
					pendingToolTaskForCall(req, name, callResult))
				continue
			}
			if callResult.Status == types.TurnWaitingApproval {
				hasWaitingApproval = true
				if callResult.PendingApproval != nil {
					result.PendingApprovals = append(result.PendingApprovals, *callResult.PendingApproval)
				}
				continue
			}
			if callResult.Status != types.TurnCompleted {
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
					continue
				}
				result.Error = fmt.Sprintf("call %q failed: %s", name, callResult.Error)
				result.Next = &types.Route{Action: types.NextCoordinate, Reason: result.Error}
				result.Turn.StopReason = types.StopFailed
				keepCompletedWork(&result, req, state, allRecords, allReply)
				logging.Error("team call failed", map[string]any{
					"flow_session_id": req.FlowSession.ID,
					"team_id":         req.Team.ID,
					"team_turn_id":    req.TeamTurn.ID,
					"call_id":         name,
					"error":           result.Error,
				})
				return result, fmt.Errorf("%s", result.Error)
			}
		}
		if hasWaitingTool || hasWaitingInput || hasWaitingApproval {
			// The whole ready batch is now represented by this TeamTurn.
			// Keep all pending calls together so Flow.Resume can wait for and
			// resume them as one aggregate rather than selecting one event.
			// Waiting is not a way to end: the turn finished (end_turn) and is
			// held open by whoever it waits for.
			result.Turn.StopReason = types.StopEndTurn
			switch {
			case hasWaitingApproval:
				result.Turn.Awaiting = types.AwaitingApproval
				result.Next = &types.Route{Action: types.NextWaitApproval, Reason: "one or more Agent Tool calls require approval"}
			case hasWaitingTool:
				result.Turn.Awaiting = types.AwaitingTool
				result.Next = &types.Route{Action: types.NextWaitTool, Reason: "one or more Agent Tool tasks are still running"}
			case waitingInput != nil:
				result.Turn.Awaiting = types.AwaitingUser
				result.Next = waitingInput.Next
			}
			result.Reply = strings.Join(allReply, "\n\n")
			return result, nil
		}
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

func limitCalls(calls map[string]types.Call, max int) map[string]types.Call {
	if max <= 0 || len(calls) <= max {
		return calls
	}
	limited := make(map[string]types.Call, max)
	for name, configured := range calls {
		if len(limited) >= max {
			break
		}
		limited[name] = configured
	}
	return limited
}
