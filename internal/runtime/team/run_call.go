package team

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// runCall executes one scheduled Call. The Run scheduler starts it as soon as
// its dependencies are satisfied and a parallel slot is free; the returned
// error is the call-level failure that ends the TeamTurn.
func (r *Runtime) runCall(
	ctx context.Context,
	states *state.Store,
	req types.TeamTurnRequest,
	state *runState,
	name string,
	configured types.Call,
	previous map[string]types.CallResult,
	// wait explains why this call started when it did: the dependency that was
	// still open, or the calls that were holding the parallel slots.
	wait callWait,
	// agents is the Run's already-snapshotted agent definitions. Passed in
	// rather than read from r.definitions so every call resolves against the
	// same tree the Run started with.
	agents map[string]types.AgentConfig,
	// rules is the same snapshot's rule definitions, passed for the same
	// reason: one TeamTurn renders every call's rules from one tree.
	rules map[string]types.RuleItem,
	// skills is the same snapshot's skill definitions, so a Skill created or
	// edited mid-conversation is injected on the next TeamTurn.
	skills map[string]types.Skill,
) (types.CallResult, error) {
	allowedTeams := req.AllowedTeams
	if allowedTeams == nil {
		allowedTeams = req.Binding.CanActivate
	}

	spec, isSpawned := state.specOf(configured.ID)
	callRecords := appendCarriedRecords(selectCallRecords(req.Records, previous, configured, state), req.CarriedRecords)
	callReq := types.CallRequest{
		FlowSession: req.FlowSession,
		FlowTurn:    req.FlowTurn,
		TeamSession: req.TeamSession,
		TeamTurn:    req.TeamTurn,
		Call:        configured,
		// Reach is the Flow's decision: the resolved AllowedTeams is
		// the binding's can_activate, or every reachable Team when the
		// binding declares none.
		AllowedTeams:       allowedTeams,
		Input:              buildCallInput(req.Input, req.Records, previous, configured),
		ContextBlocks:      append([]types.ContextBlock(nil), req.ContextBlocks...),
		Records:            callRecords,
		DispatchParams:     req.DispatchParams,
		CallTurnID:         fmt.Sprintf("%s:%s", req.TeamTurn.ID, configured.ID),
		AgentTurnID:        fmt.Sprintf("%s:%s", req.TeamTurn.ID, configured.ID),
		Attempt:            req.TeamTurn.Attempt,
		RecoveryOf:         req.TeamTurn.RecoveryOf,
		ResumeCheckpointID: req.ResumeCheckpointID,
		ResumeTaskID:       req.ResumeTaskID,
		Limits:             req.Limits,
		StateConfig:        req.Team.State,
		Steering:           req.Steering,
	}
	if isSpawned {
		// "## Your Item" (design 21 §4.4): a synthetic call receives
		// its spawn item as the fanout_item block, exactly like an
		// inline spawned child.
		itemJSON, marshalErr := json.Marshal(spec.Item)
		if marshalErr != nil {
			callResult := types.CallResult{Status: types.TurnFailed, Error: marshalErr.Error()}
			return callResult, fmt.Errorf("call %q: encode spawn item: %w", name, marshalErr)
		}
		callReq.ContextBlocks = append([]types.ContextBlock{{
			Kind: "fanout_item", Text: string(itemJSON), Source: "spawn",
			Stability: "dynamic", Priority: 85,
		}}, callReq.ContextBlocks...)
	}
	if callReq.Input != "" && !hasContextBlock(callReq.ContextBlocks, "input") {
		callReq.ContextBlocks = append(callReq.ContextBlocks, types.ContextBlock{
			Kind: "input", Text: callReq.Input, Source: originSource(req.FlowTurn.Origin),
			Stability: "dynamic", Priority: 80, Compressible: true,
		})
	}
	resume := req.ResumeCalls[name]
	if resume.CallTurnID == "" && req.ResumeCallID == name {
		resume.CallTurnID = req.ResumeCallTurnID
		resume.CheckpointID = req.ResumeCheckpointID
		resume.TaskID = req.ResumeTaskID
		resume.ApprovalID = req.ResumeApprovalID
		resume.Approval = req.ResumeApproval
	}
	if resume.CallTurnID != "" {
		callReq.CallTurnID = resume.CallTurnID
		callReq.AgentTurnID = resume.CallTurnID
	}
	if req.ResumeCallID == name && req.ResumeInput != "" {
		callReq.Input = req.ResumeInput
	}
	callReq.ResumeCheckpointID = resume.CheckpointID
	callReq.ResumeTaskID = resume.TaskID
	callReq.ResumeApprovalID = resume.ApprovalID
	callReq.ResumeApproval = resume.Approval
	if configured.Type == types.CallAgent {
		agent, ok := agents[configured.AgentID]
		if !ok {
			callResult := types.CallResult{
				Status: types.TurnFailed,
				Error:  fmt.Sprintf("agent definition %q not found", configured.AgentID),
			}
			return callResult, fmt.Errorf("call %q: %s", name, callResult.Error)
		}
		if r.knowledge != nil {
			// A fixed pointer block, not a retrieval result: it names the
			// knowledge directories this caller may grep and says so. It
			// therefore does not depend on the query, which is why it is
			// `stable` and `Placement: system` — see below.
			//
			// The agent id has to be the one the path filter will use for
			// this call, not the definition's name. For an ordinary call
			// the two are the same; for a synthetic spawned call they are
			// not — the child runs under the target agent's definition but
			// under its own request id — and naming the definition's tree
			// would advertise a directory the filter denies to the actual
			// caller. Same reasoning as internal/agent/bash_gate.go.
			agentID := configured.AgentID
			if isSpawned {
				agentID = spec.AgentID
			}
			if text := r.knowledge.Text(ctx, agentID, req.Team.ID); text != "" {
				callReq.ContextBlocks = append(callReq.ContextBlocks, types.ContextBlock{
					Kind: "knowledge", Text: text,
					// `user`, not `system`. Caching and compaction are
					// decided by position, not by role: the renderer puts
					// this block immediately after the system prompt, so it
					// still sits in the cacheable prefix and inside the
					// anchor region compaction protects. Keeping it out of
					// the system prompt is about authority — retrieved
					// reference material must not read as an instruction —
					// and it makes the channel explicit via
					// <system-reminder>.
					Source: "knowledge", Placement: "user",
					// `stable` records the block's variation, which did not
					// change with the placement: it is a function of the
					// agent's *identity* (which directories it owns) alone,
					// so it is byte-identical across turns. It DOES change
					// when the agent gains its first private entry — a
					// configuration event, so a cache epoch is the right
					// granularity.
					Stability: "stable", Priority: 90,
					// Not compressible: it is small, fixed and load-bearing
					// (the model must know where to look before it looks).
					// Compacting it away would silently disable knowledge
					// lookup for the rest of the session.
					Compressible: false,
				})
			}
		}
		if r.skills != nil {
			prompts, tools := r.skills.Inject(skills, agent.Skills)
			if text := strings.TrimSpace(strings.Join(prompts, "\n\n")); text != "" {
				callReq.ContextBlocks = append(callReq.ContextBlocks, types.ContextBlock{
					Kind: "skills", Text: text, Source: "skill",
					Placement: "system", Stability: "stable", Priority: 80,
				})
			}
			// agent is a struct copy, but Tools.Builtin shares its
			// backing array with the published definition tree.
			// appendUnique may write through the slice's spare
			// capacity, which would mutate a tree other concurrent
			// turns are still reading — copy before appending so the
			// skill tools land only on this call's local copy.
			agent.Tools.Builtin = appendUnique(
				append([]string(nil), agent.Tools.Builtin...),
				tools...,
			)
		}
		// Resident rules go into the system prompt; conditional ones
		// travel with the request and are injected by the Agent loop when
		// a tool touches a matching path. The split is by declaration, not
		// by guessing: a rule with paths is a directory contract.
		if text := r.renderResidentRules(ctx, rules, agent.Rules, configured.AgentID, req.Team.ID); text != "" {
			callReq.ContextBlocks = append(callReq.ContextBlocks, types.ContextBlock{
				Kind: "rules", Text: text, Source: "rule",
				Placement: "system", Stability: "stable", Priority: 90,
			})
		}
		callReq.ConditionalRules = r.conditionalRules(ctx, rules, agent.Rules, configured.AgentID, req.Team.ID)
		callReq.AgentDefinition = &agent
		// State routing (design 26): the snapshot is never injected.
		// Every Agent that declares the State tool gets the pointer,
		// spawned or not — the tool reads the same cross-session scope
		// in both cases. The session-scoped per-call state has no tool
		// to read it, which is why it is written for audit and not sent
		// to the model; sending it is what let a previous turn's verdict
		// answer a new question.
		if agent.Tools.HasBuiltin("State") {
			callReq.ContextBlocks = append(callReq.ContextBlocks, types.ContextBlock{
				Kind: "state_pointer", Text: agentStatePointer(configured.AgentID, req.FlowSession.ID, req.TeamSession.ID, req.TeamTurn.TeamID), Source: "agent_state",
				// Stable for a given agent (the path does not change), so it
				// stays in the cached prefix; system placement keeps it a
				// policy rather than conversation.
				Placement: "system", Stability: "stable", Priority: 60,
			})
		}
	}
	callReq.ContextBlocks = buildContextBlocks(callReq)

	// Depth propagation (runChild parity): the synthetic call's own
	// Spawn calls must see the spawn depth. Same-agent instances now
	// run concurrently; their shared state is protected by the
	// short-held agent-level CRUD lock inside the state Store (design
	// doc 26 §5), not by a whole-turn lock.
	execCtx := ctx
	if isSpawned {
		execCtx = agentstore.WithSpawnDepth(ctx, spec.Depth)
	}
	if err := r.appendCallStarted(ctx, callReq, spec, wait); err != nil {
		return types.CallResult{Status: types.TurnFailed, Error: err.Error()}, err
	}
	callResult, err := r.executors.Execute(execCtx, callReq)
	if err != nil {
		logging.ErrorUnlessCancelled(err, "call executor failed", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.Team.ID,
			"team_turn_id":    req.TeamTurn.ID,
			"call_id":         name,
			"call_type":       string(configured.Type),
		})
	}
	if callReq.ResumeApproval != nil {
		decision := *callReq.ResumeApproval
		callResult.Approval = &decision
	}
	if err == nil && callResult.Status == types.TurnCompleted && states != nil {
		if isSpawned {
			// Agent state routing: persist to the current instance scope with the
			// same deterministic update inline children apply.
			if stateErr := saveSpawnedAgentState(ctx, states, req.FlowSession.ID, req.TeamSession.ID, req.TeamTurn.TeamID, *spec, callResult); stateErr != nil {
				err = stateErr
				callResult.Status = types.TurnFailed
				callResult.Error = stateErr.Error()
			}
		} else if req.Team.State.Enabled {
			if stateErr := r.saveAgentState(ctx, states, req, configured, callResult); stateErr != nil {
				err = stateErr
				callResult.Status = types.TurnFailed
				callResult.Error = stateErr.Error()
			}
		}
	}
	callErr := error(nil)
	if err != nil {
		callErr = fmt.Errorf("call %q: %w", name, err)
	}
	if callResult.Status == types.TurnWaitingInput ||
		callResult.Status == types.TurnWaitingTool ||
		callResult.Status == types.TurnWaitingApproval {
		if eventErr := r.appendCallWaiting(ctx, callReq, callResult, spec); eventErr != nil && callErr == nil {
			callErr = eventErr
		}
		return callResult, callErr
	}
	if eventErr := r.appendCallCompleted(ctx, callReq, callResult, spec); eventErr != nil && callErr == nil {
		callErr = eventErr
	}
	return callResult, callErr
}
