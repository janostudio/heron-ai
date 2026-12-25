package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/tool/script"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (t *TurnLoop) selectAsyncTool(agent types.AgentConfig, calls []types.ToolCall) (types.ToolCall, bool) {
	if len(agent.Loop.AsyncTools) == 0 {
		return types.ToolCall{}, false
	}
	allowed := make(map[string]struct{}, len(agent.Loop.AsyncTools))
	for _, name := range agent.Loop.AsyncTools {
		allowed[name] = struct{}{}
	}
	for _, call := range calls {
		if _, ok := allowed[call.Name]; ok {
			return call, true
		}
	}
	return types.ToolCall{}, false
}

func asyncTaskID(req types.AgentRequest, call types.ToolCall) string {
	base := req.AgentTurnID
	if base == "" {
		base = req.CallID
	}
	if base == "" {
		base = "agent"
	}
	return fmt.Sprintf("%s:%s", base, call.ID)
}

func countFileChanges(operations []types.WorkspaceOperation) int {
	count := 0
	for _, operation := range operations {
		if operation.Kind == "write" {
			count++
		}
	}
	return count
}

func (t *TurnLoop) executeToolCalls(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, round, maxParallel int, calls []types.ToolCall) []*types.ToolResult {
	callable := agent.Tools.CallableBuiltin()
	allowed := make(map[string]struct{}, len(callable)+len(agent.Tools.Custom)+len(agent.Tools.MCP))
	for _, name := range callable {
		allowed[name] = struct{}{}
	}
	for _, name := range agent.Tools.Custom {
		allowed[name] = struct{}{}
	}
	for _, name := range agent.Tools.MCP {
		allowed[name] = struct{}{}
	}
	// Collect is the protocol half of Team/Spawn, not an optional capability.
	// When a background result comes back the engine writes an assistant
	// tool_call named Collect into the transcript so the protocol keeps its
	// call/result pairing; the model then copies that call in later rounds. An
	// agent allowed to hand work out but not to collect it gets every copied
	// call rejected with "tool is not allowed", cannot tell what went wrong,
	// and retries until its rounds run out (minimal two-Team fixture,
	// 2026-10-27: the entry agent produced no final reply).
	//
	// Granting it here rather than requiring every Agent definition to list it
	// keeps the two halves together: whoever can Team can Collect.
	if _, teams := allowed[TeamToolName]; teams {
		allowed["Collect"] = struct{}{}
	}
	if _, spawns := allowed["Spawn"]; spawns {
		allowed["Collect"] = struct{}{}
	}
	// A long-running MCP tool call yields a task handle that the model collects
	// with Collect; the same pairing rule applies as for Team/Spawn.
	if len(agent.Tools.MCP) > 0 {
		allowed["Collect"] = struct{}{}
	}
	filtered := make([]types.ToolCall, len(calls))
	copy(filtered, calls)
	// Why a call never reaches the executor, keyed by position in the batch.
	// This used to be encoded by blanking Name and stuffing the reason into
	// Arguments, which made the reason unreadable without reverse-engineering
	// the arguments and rewrote the call the model made: the tool_call event is
	// supposed to show the arguments as sent.
	availableNames := make([]string, 0, len(allowed))
	for name := range allowed {
		availableNames = append(availableNames, name)
	}
	sort.Strings(availableNames)
	notAllowedMsg := "tool is not allowed for this Agent; tools it can call: " + strings.Join(availableNames, ", ")
	if _, canDelegate := allowed[TeamToolName]; canDelegate {
		notAllowedMsg += "; delegate work that needs other tools with Team"
	}
	rejected := make(map[int]string, len(calls))
	for i, call := range filtered {
		if _, ok := allowed[call.Name]; !ok {
			rejected[i] = notAllowedMsg
		}
	}
	// A tool the definition moved into the sandbox is callable only from inside a
	// program. The schema no longer offers it, and this is where "not offered"
	// becomes "not accepted": every sandbox tool passes the allowlist above (that
	// is what lets a program call it), so a model that emits the name anyway would
	// otherwise be served exactly as if the surface had never been narrowed.
	for i, call := range filtered {
		if _, ok := rejected[i]; ok {
			continue
		}
		if _, _, insideProgram := script.StepFromContext(ctx); insideProgram {
			continue
		}
		if reason, sandboxOnly := sandboxOnlyReason(agent, call.Name); sandboxOnly {
			rejected[i] = reason
		}
	}
	// A model may omit the tool call id. The started/completed/failed events
	// share this value as their pairing key, so it has to exist before the
	// first event is emitted and must not change afterwards.
	for i := range filtered {
		if filtered[i].ID == "" {
			filtered[i].ID = fmt.Sprintf("tc-%d-%d", round, i)
		}
	}
	for i, call := range filtered {
		// Already refused for a reason of its own; the policy has nothing to add
		// and must not overwrite it.
		if _, ok := rejected[i]; ok {
			continue
		}
		decision, reason, policyErr := t.toolDecision(ctx, agent, req, call)
		if policyErr != nil {
			rejected[i] = policyErr.Error()
			continue
		}
		if decision == ToolDeny {
			rejected[i] = reason
			continue
		}
		if decision == ToolRequireApproval {
			return approvalResults(filtered, rejected, i, req, reason)
		}
	}
	if batch, ok := t.toolExecutor.(BatchToolExecutor); ok && parallelToolsEnabled(agent) {
		results := make([]*types.ToolResult, len(filtered))
		parallelCalls := make([]types.ToolCall, 0, len(filtered))
		parallelIndexes := make([]int, 0, len(filtered))
		for i, call := range filtered {
			if why, ok := rejected[i]; ok {
				results[i] = t.rejectToolCall(ctx, agent, req, round, calls[i], call, why)
				continue
			}
			if err := t.executeHook(ctx, HookOnToolStart, hookPayload(agent, req, round, &call, nil)); err != nil {
				t.emitErrorHook(ctx, agent, req, round, err)
				results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, err.Error())
				continue
			}
			t.emitAgentEvent(ctx, req, round, types.EventToolCallStarted, map[string]any{
				"round":        round,
				"tool_name":    call.Name,
				"tool_call_id": call.ID,
				"arguments":    call.Arguments,
			})
			parallelCalls = append(parallelCalls, call)
			parallelIndexes = append(parallelIndexes, i)
		}
		batchResults := NewToolBatchExecutor(batch, maxParallel, true).Execute(ctx, parallelCalls)
		for i, result := range batchResults {
			t.normalizePauseRequest(req, parallelCalls[i], result)
			results[parallelIndexes[i]] = result
			t.emitToolEndHook(ctx, agent, req, round, parallelCalls[i], result)
			if result != nil && result.Success {
				fields := toolResultEventFields(result)
				fields["round"] = round
				fields["tool_name"] = parallelCalls[i].Name
				fields["tool_call_id"] = parallelCalls[i].ID
				t.emitAgentEvent(ctx, req, round, types.EventToolCallCompleted, fields)
			} else {
				errMsg := "tool returned nil result"
				if result != nil && result.Error != "" {
					errMsg = result.Error
				}
				fields := toolFailureEventFields(result, errMsg)
				fields["round"] = round
				fields["tool_name"] = parallelCalls[i].Name
				fields["tool_call_id"] = parallelCalls[i].ID
				t.emitAgentEvent(ctx, req, round, types.EventToolCallFailed, fields)
			}
		}
		return results
	}

	results := make([]*types.ToolResult, len(filtered))
	for i, call := range filtered {
		if why, ok := rejected[i]; ok {
			results[i] = t.rejectToolCall(ctx, agent, req, round, calls[i], call, why)
			continue
		}
		if t.toolExecutor == nil {
			results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, "tool executor is nil")
			continue
		}
		if err := t.executeHook(ctx, HookOnToolStart, hookPayload(agent, req, round, &call, nil)); err != nil {
			t.emitErrorHook(ctx, agent, req, round, err)
			results[i] = t.rejectToolCall(ctx, agent, req, round, call, call, err.Error())
			continue
		}
		t.emitAgentEvent(ctx, req, round, types.EventToolCallStarted, map[string]any{
			"round":        round,
			"tool_name":    call.Name,
			"tool_call_id": call.ID,
			"arguments":    call.Arguments,
		})
		result, err := t.toolExecutor.Execute(ctx, call.Name, call.Arguments)
		if err != nil {
			logging.Error("tool execution failed", map[string]any{
				"flow_session_id": req.FlowSessionID,
				"flow_turn_id":    req.FlowTurnID,
				"call_id":         req.CallID,
				"agent_id":        req.AgentID,
				"team_id":         req.TeamID,
				"round":           round,
				"span_id":         toolSpanID(req, call.ID),
				"tool_name":       call.Name,
				"error":           err.Error(),
			})
			result = &types.ToolResult{Success: false, Error: err.Error()}
		}
		if result == nil {
			result = &types.ToolResult{Success: false, Error: "tool returned nil result"}
		}
		if result.Success {
			fields := toolResultEventFields(result)
			fields["round"] = round
			fields["tool_name"] = call.Name
			fields["tool_call_id"] = call.ID
			t.emitAgentEvent(ctx, req, round, types.EventToolCallCompleted, fields)
		} else {
			fields := toolFailureEventFields(result, result.Error)
			fields["round"] = round
			fields["tool_name"] = call.Name
			fields["tool_call_id"] = call.ID
			t.emitAgentEvent(ctx, req, round, types.EventToolCallFailed, fields)
		}
		t.normalizePauseRequest(req, call, result)
		results[i] = result
		t.emitToolEndHook(ctx, agent, req, round, call, result)
	}
	return results
}

// normalizePauseRequest fills the parts of a mid-program approval that only the
// turn loop knows.
//
// Two things are added to what the sandbox produced:
//   - the request id, which is how a later resume says "this is the question I am
//     answering"; the sandbox has no agent turn id, so it cannot mint one.
//   - the resume coordinates, appended to the call arguments: the resumed turn
//     re-issues the same REPL call, and those two values are what let it skip the
//     finished steps and run exactly the approved one.
func (t *TurnLoop) normalizePauseRequest(req types.AgentRequest, call types.ToolCall, result *types.ToolResult) {
	if result == nil || result.PendingApproval == nil || result.PendingApproval.RequestID != "" {
		return
	}
	pending := result.PendingApproval
	pending.RequestID = approvalID(req, call)
	// The parked tool is the one that ran; a paused program must resume by being
	// re-issued, never by calling the step's tool with the program's arguments.
	pending.ToolName = call.Name
	pending.CallID = req.CallID
	pending.ToolCallID = call.ID
	pending.Channel = "agent"
	if pending.RequestedAt.IsZero() {
		pending.RequestedAt = time.Now().UTC()
	}
	args := make(map[string]any, len(call.Arguments)+4)
	for key, value := range call.Arguments {
		args[key] = value
	}
	if meta, ok := result.Metadata, true; ok && meta != nil {
		if id, ok := meta["script_id"].(string); ok && id != "" {
			args["resume_script_id"] = id
		}
		if step, ok := meta["step"]; ok {
			args["resume_step"] = step
		}
		// No third key: the validator rejects parameters a tool does not declare, and
		// the step's tool already travels in the approval reason.
	}
	pending.Arguments = args
	result.Next = &types.Route{Action: types.NextWaitApproval, Reason: pending.Reason}
}

func (t *TurnLoop) toolDecision(ctx context.Context, agent types.AgentConfig, req types.AgentRequest, call types.ToolCall) (ToolDecision, string, error) {
	// The knowledge gate (bash_gate.go) is checked here, before the policy, and
	// deliberately not in executeToolCalls' allowlist.
	//
	// executeToolCalls is NOT the only path from a model's ToolCall to an
	// executed Tool. There are three, and the other two are easy to miss
	// because they do not touch the allowlist at all:
	//
	//	executeToolCalls  ~1265  the ordinary batch path
	//	the async path    ~760   selectAsyncTool -> toolDecision -> taskRunner
	//	approval resume   ~330   checkpoint.PendingApproval -> toolDecision -> Execute
	//
	// The async path dispatches through the durable task runner and the resume
	// path re-runs a call that was stored before the gate existed — a checkpoint
	// written by an older build, or by an agent whose tree gained an entry
	// between the approval being requested and granted. Putting the gate only in
	// the allowlist would leave both open, and the resume path in particular
	// would execute a Bash command that the schema layer had already stopped
	// advertising.
	//
	// toolDecision is the one place all three already consult, so gating here
	// covers the paths by construction rather than by three call sites agreeing
	// to remember.
	if decision, reason, denied := t.knowledgeGateDecision(ctx, agent, req, call); denied {
		return decision, reason, nil
	}
	decision, reason, err := t.toolPolicyFor(ctx).Check(ctx, ToolPolicyRequest{
		Agent: agent, Call: call, FlowID: req.FlowSessionID, TeamID: req.TeamID, CallID: req.CallID,
	})
	if err != nil {
		return decision, reason, err
	}
	if decision == ToolDeny {
		return decision, reason, nil
	}
	// A statement inside a REPL program cannot ask a question mid-run. Two answers
	// are possible, and which one applies depends on who already said yes:
	//   - the posture asks about this tool, and the human approved the program before it
	//     started → the grant covers the call and it runs;
	//   - nothing approved it — a restricted command in a Flow that otherwise allows
	//     shell, for instance → refuse here, before the effect, with a reason that
	//     names the way out. That is a decision, not a wait.
	//
	// The step marker is required, not incidental: it is the only thing that
	// distinguishes "a statement inside a program" from "the program call itself".
	if decision == ToolRequireApproval && inScript(ctx) {
		if grant := script.GrantFromContext(ctx); grant != nil {
			scriptID, step, _ := script.StepFromContext(ctx)
			if grant.CoversStep(scriptID, step) {
				grant.RecordStep()
				return ToolAllow, "approved for this step: " + reason, nil
			}
			if grant.Covers(call.Name) {
				grant.Record(call.Name)
				return ToolAllow, "approved with this " + ScriptToolName + " call: " + reason, nil
			}
		}
		// No approval covers this step. Return the ask and let the sandbox pause the
		// program there: the turn parks as waiting_approval, and the resumed run
		// replays the finished steps and executes this one under the answer.
		if agent.HITL == nil || !agent.HITL.Enabled {
			// Nothing can answer this step. It is refused instead of parked, and the
			// refusal is marked so the sandbox skips it: parking would wait for an
			// answer that does not exist, and failing the step would discard every
			// step the program already ran.
			return ToolDeny, stepRefusedPrefix + reason + " (this Agent has hitl disabled, so the step cannot be approved; running the same command again will be refused too)", nil
		}
		return ToolRequireApproval, reason, nil
	}
	// A REPL call itself is not a capability question. Whether a program may do
	// something is decided per step while it runs: the sandbox pauses at the first
	// step whose tool needs a human, and the answer covers that step only. There is
	// no upfront approval any more — it asked the human to approve a program whose
	// statements they could not see, which carried no information.
	if isScriptTool(call.Name) {
		return decision, reason, nil
	}
	if decision == ToolRequireApproval {
		if agent.HITL == nil || !agent.HITL.Enabled {
			return ToolDeny, "Tool requires approval but Agent HITL is disabled", nil
		}
		return decision, reason, nil
	}
	// An Agent can be told to stop at specific tools. This is the only switch
	// that works for a tool whose own answer is "routine": Define is routine in
	// general and consequential for one Agent, and the tool cannot tell which
	// Agent is calling it.
	if toolRequiresHumanAnswer(agent.HITL, call.Name) {
		if agent.HITL == nil || !agent.HITL.Enabled {
			return ToolDeny, fmt.Sprintf("%s is listed in hitl.require but this Agent has hitl disabled, so it cannot be approved", call.Name), nil
		}
		return ToolRequireApproval, fmt.Sprintf("%s is listed in hitl.require", call.Name), nil
	}
	if aware, ok := t.toolExecutor.(ApprovalAwareToolExecutor); ok {
		required, approvalErr := aware.NeedsApproval(call.Name, call.Arguments)
		if approvalErr != nil {
			return ToolDeny, approvalErr.Error(), nil
		}
		if required {
			if agent.HITL == nil || !agent.HITL.Enabled {
				return ToolDeny, "tool requires approval but Agent HITL is disabled", nil
			}
			return ToolRequireApproval, "tool requires human approval", nil
		}
	}
	return decision, reason, nil
}

// approvalResults ends a Tool batch at an approval gate. The call at index is
// the one waiting for a human; every other call in the same model response is
// left unexecuted.
//
// Those untouched calls still need a result, and it has to be a real one:
// the assistant message already carries all N tool_calls, and the request the
// provider validates pairs them with N tool messages. Returning nil here made
// Run skip them (it treats a nil result as "nothing to report"), so a resumed
// turn sent N tool_calls with one tool reply and strict providers rejected the
// whole request with 400. The resumed turn only ever fills in the approval, so
// nothing else would ever have produced those messages.
func approvalResults(calls []types.ToolCall, rejected map[int]string, index int, req types.AgentRequest, reason string) []*types.ToolResult {
	results := make([]*types.ToolResult, len(calls))
	call := calls[index]
	pending := &types.AgentPendingApproval{
		RequestID:   approvalID(req, call),
		CallID:      req.CallID,
		ToolCallID:  call.ID,
		ToolName:    call.Name,
		Arguments:   call.Arguments,
		Reason:      reason,
		RequestedAt: time.Now().UTC(),
		Channel:     "agent",
	}
	results[index] = &types.ToolResult{
		Success:         false,
		Error:           "tool approval required",
		Next:            &types.Route{Action: types.NextWaitApproval, Reason: reason},
		PendingApproval: pending,
	}
	// NextProceed, not nil: it keeps the loop's outcome scan from mistaking
	// these for the turn's routing decision, while still producing the tool
	// message the pairing requires.
	for i := range results {
		if i == index {
			continue
		}
		// A call that was already going to be refused keeps its own reason: the
		// batch stopping for approval is not why it did not run.
		if why, ok := rejected[i]; ok {
			results[i] = &types.ToolResult{
				Success: false,
				Error:   why,
				Next:    &types.Route{Action: types.NextProceed},
			}
			continue
		}
		results[i] = &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf(
				"not executed: another Tool call in this batch (%q) is waiting for human approval",
				call.Name,
			),
			Next: &types.Route{Action: types.NextProceed},
		}
	}
	return results
}

func approvalID(req types.AgentRequest, call types.ToolCall) string {
	base := req.AgentTurnID
	if base == "" {
		base = req.CallID
	}
	if base == "" {
		base = "agent"
	}
	return fmt.Sprintf("%s:approval:%s", base, call.ID)
}
