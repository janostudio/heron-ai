package flow

import (
	"context"

	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	// taskSessionOverflowDefaultWait is the fallback wait when the configured
	// timeout is unset.
	taskSessionOverflowDefaultWait = 60 * time.Second
	// taskSessionOverflowPollInterval is how often a queued dispatch re-reads
	// the active-instance count. The wait is a timer loop, not a busy spin.
	taskSessionOverflowPollInterval = 25 * time.Millisecond
)

type taskDispatch struct {
	sessionSeq    int
	dispatchCount int
	reopenCount   int
	reopened      bool
	created       bool
	depth         int
	taskContextID string
	taskSessions  map[string]struct{}
	authorization *types.AuthorizationGrant
	// dispatchedBy is the owner kept on the instance: a continuation by the
	// person in the session must not take ownership away from the dispatcher.
	dispatchedBy *types.TeamSessionRef
}

// resolveTaskDispatch finds the instance a task_key already owns, or allocates
// the next ordinal.
//
// Ownership is fixed to the dispatcher: another instance handing over the same
// key is refused instead of silently taking the task over. A closed instance is
// reused (reopened) rather than replaced, which is what keeps one business task
// in one conversation.
func (r *Runtime) resolveTaskDispatch(
	ctx context.Context,
	sessionID, teamID, taskKey string,
	dispatcher *types.TeamSessionRef,
) (taskDispatch, error) {
	// Allocating "the next ordinal" is a read-then-write over the event stream:
	// two dispatches from the same response read the same max and both pick
	// max+1, which makes the second instance collide with the first on its busy
	// key and get refused as "already running". The ordinal is a per-session
	// resource, so it is allocated under one lock.
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	if r.allocatedSeq == nil {
		r.allocatedSeq = make(map[string]int)
	}
	if dispatcher == nil || strings.TrimSpace(dispatcher.TeamSessionID) == "" {
		return taskDispatch{}, fmt.Errorf(
			"team %q uses lifecycle isolated; the caller instance is required to own the task", teamID)
	}
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return taskDispatch{}, err
	}
	latest := make(map[string]types.TeamSession)
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
			session, ok := decodeTeamSession(event.Payload)
			if !ok {
				continue
			}
			latest[session.ID] = session
		}
	}

	maxSeq := 0
	// Ordinals allocated a moment ago may not be in the stream yet: the instance
	// this call allocated is written after the lock is released. Without this
	// floor, the next dispatch reads the same max and picks the same number.
	if allocated := r.allocatedSeq[sessionID]; allocated > maxSeq {
		maxSeq = allocated
	}
	dispatcherDepth := 0
	dispatcherContext := ""
	taskSessions := make(map[string]struct{})
	var match *types.TeamSession
	for _, session := range latest {
		if session.TaskKey == taskKey && session.IsIsolated() {
			taskSessions[session.ID] = struct{}{}
		}
		if session.TeamID != teamID || !session.IsIsolated() {
			continue
		}
		if session.SessionSeq > maxSeq {
			maxSeq = session.SessionSeq
		}
		if session.ID == dispatcher.TeamSessionID {
			dispatcherDepth = session.TaskDepth
			dispatcherContext = session.TaskContextID
		}
		if session.TaskKey != taskKey {
			continue
		}
		if session.DispatchedBy == nil || session.DispatchedBy.TeamSessionID != dispatcher.TeamSessionID {
			allowed := false
			if defs := r.definitions.Snapshot(); defs != nil && defs.Flow.AllowUserTaskContinue &&
				dispatcher != nil && dispatcher.TeamSessionID == sessionID {
				allowed = true
			}
			if !allowed {
				owner := ""
				if session.DispatchedBy != nil {
					owner = session.DispatchedBy.TeamSessionID
				}
				return taskDispatch{}, fmt.Errorf(
					"task %q is owned by %q; only its dispatcher may continue it", taskKey, owner)
			}
		}
		copied := session
		match = &copied
	}

	if match == nil {
		next := maxSeq + 1
		r.allocatedSeq[sessionID] = next
		return taskDispatch{
			sessionSeq:    next,
			dispatchCount: 1,
			created:       true,
			depth:         dispatcherDepth + 1,
			// A sub-task belongs to the dispatcher's task context; a Task
			// dispatched by a shared instance roots a new one (set later
			// from its own id).
			taskContextID: dispatcherContext,
			taskSessions:  taskSessions,
		}, nil
	}
	plan := taskDispatch{
		sessionSeq:    match.SessionSeq,
		dispatchCount: match.DispatchCount + 1,
		reopenCount:   match.ReopenCount,
		depth:         match.TaskDepth,
		taskContextID: match.TaskContextID,
		taskSessions:  taskSessions,
		authorization: match.Authorization,
		dispatchedBy:  match.DispatchedBy,
	}
	if match.Status == types.SessionClosed {
		plan.reopened = true
		plan.reopenCount = match.ReopenCount + 1
	}
	return plan, nil
}

// resolveUserDispatch is resolveTaskDispatch for a message a person sent: the
// Flow session itself is the dispatcher, which is what makes an instance a
// person started theirs to continue and to close.
func (r *Runtime) resolveUserDispatch(ctx context.Context, sessionID, teamID, taskKey string) (taskDispatch, error) {
	return r.resolveTaskDispatch(ctx, sessionID, teamID, taskKey, &types.TeamSessionRef{TeamSessionID: sessionID})
}

// instanceSeqOf returns the ordinal of the instance taskKey already owns under
// teamID in this session. 0 means no such instance: a task_key nobody has run yet
// is a new instance, whose busy key is still free.
func (r *Runtime) instanceSeqOf(ctx context.Context, sessionID, teamID, taskKey string) int {
	if strings.TrimSpace(taskKey) == "" {
		return 0
	}
	instances, err := r.loadTeamInstances(ctx, sessionID)
	if err != nil {
		return 0
	}
	for _, instance := range instances[teamID] {
		if instance.IsIsolated() && instance.TaskKey == taskKey {
			return instance.SessionSeq
		}
	}
	return 0
}

// userActivation builds the activation for a message a person sent at target.
// A shared target is one activation of the Team; an isolated one is the
// instance its task_key names, resolved here so the instance's identity — seq,
// task context, dispatcher — is settled once instead of on each path that runs
// or queues the message.
func (r *Runtime) userActivation(ctx context.Context, sessionID, target, taskKey string, force bool) (activation, error) {
	if !r.isolatedBinding(target) {
		return activation{teamID: target, force: force, userStarted: true}, nil
	}
	plan, err := r.resolveUserDispatch(ctx, sessionID, target, taskKey)
	if err != nil {
		return activation{}, err
	}
	var slot *taskSlotReservation
	if plan.created {
		defs := r.definitions.Snapshot()
		var limitErr error
		slot, limitErr = r.checkTaskLimits(ctx, sessionID, plan, defs.Limits.WithDefaults(),
			"close a finished task before starting another", false)
		if limitErr != nil {
			return activation{}, limitErr
		}
	}
	owner := plan.dispatchedBy
	if owner == nil {
		owner = &types.TeamSessionRef{TeamSessionID: sessionID}
	}
	return activation{
		teamID:        target,
		force:         force,
		userStarted:   true,
		sessionSeq:    plan.sessionSeq,
		taskKey:       taskKey,
		taskContextID: plan.taskContextID,
		taskDepth:     plan.depth,
		authorization: plan.authorization,
		dispatchedBy:  owner,
		dispatchCount: plan.dispatchCount,
		reopenCount:   plan.reopenCount,
		reopened:      plan.reopened,
		taskSlot:      slot,
	}, nil
}

// checkTaskLimits enforces the per-session ceilings on a new instance. hint says
// what to do about the active-instance ceiling: the Team tool closes tasks with
// TeamSession(action=close), which a person cannot call.
//
// mayQueue says this dispatch is allowed to wait for an active-instance slot
// when limits.TaskSessionOverflow is "queue". Only the durable async Team
// dispatch may queue; a person's turn always fails at once, so a full ceiling
// never blocks a user.
//
// On success it returns a reservation that holds one active-instance slot until
// the instance's created event is written (or the dispatch fails): the check
// and the reservation happen under one lock, so concurrent waiters that wake on
// the same freed slot cannot all pass the ceiling.
func (r *Runtime) checkTaskLimits(ctx context.Context, sessionID string, plan taskDispatch, limits types.RuntimeLimits, hint string, mayQueue bool) (*taskSlotReservation, error) {
	if plan.depth > limits.MaxTaskContextDepth {
		return nil, fmt.Errorf("task nesting depth %d exceeds the limit %d; hand the work back to the parent task instead of nesting further",
			plan.depth, limits.MaxTaskContextDepth)
	}
	return r.reserveTaskSlot(ctx, sessionID, limits, hint, mayQueue)
}

// taskSlotReservation holds one active-instance slot from the moment a dispatch
// passes the ceiling check until the instance is active in the event stream.
type taskSlotReservation struct {
	runtime   *Runtime
	sessionID string
	// released is guarded by runtime.taskSlotMu.
	released bool
}

// Release gives the slot back. It is idempotent and nil-safe: the paths that
// write the active event and the failure paths both call it.
func (t *taskSlotReservation) Release() {
	if t == nil || t.runtime == nil {
		return
	}
	r := t.runtime
	r.taskSlotMu.Lock()
	defer r.taskSlotMu.Unlock()
	if t.released {
		return
	}
	t.released = true
	if r.taskSlotsPending[t.sessionID] > 0 {
		r.taskSlotsPending[t.sessionID]--
	}
}

// reserveTaskSlot checks the ceiling and takes one pending slot atomically.
//
// Reading the active count and deciding to proceed are one locked step: with
// N waiters polling the same freed slot, a lock-free check lets all of them
// see active = limit-1 and pass. pending counts the dispatches that passed the
// check but whose created event is not written yet, so active + pending <= limit
// holds at every moment.
func (r *Runtime) reserveTaskSlot(ctx context.Context, sessionID string, limits types.RuntimeLimits, hint string, mayQueue bool) (*taskSlotReservation, error) {
	timeout := time.Duration(limits.TaskSessionOverflowTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = taskSessionOverflowDefaultWait
	}
	deadline := time.Now().Add(timeout)
	for {
		r.taskSlotMu.Lock()
		active, err := r.activeTaskCount(ctx, sessionID)
		if err != nil {
			r.taskSlotMu.Unlock()
			return nil, fmt.Errorf("count active task instances: %v", err)
		}
		pending := r.taskSlotsPending[sessionID]
		if active+pending < limits.MaxActiveTeamSessions {
			if r.taskSlotsPending == nil {
				r.taskSlotsPending = make(map[string]int)
			}
			r.taskSlotsPending[sessionID] = pending + 1
			r.taskSlotMu.Unlock()
			return &taskSlotReservation{runtime: r, sessionID: sessionID}, nil
		}
		r.taskSlotMu.Unlock()
		if !mayQueue || limits.TaskSessionOverflow != types.TaskSessionOverflowQueue {
			metrics.Inc(metricTaskSessionRejected)
			return nil, fmt.Errorf("session already has %d active task instances (limit %d); %s",
				active, limits.MaxActiveTeamSessions, hint)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("session still has %d active task instances (limit %d) after waiting %s; %s",
				active, limits.MaxActiveTeamSessions, timeout, hint)
		}
		wait := taskSessionOverflowPollInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("waiting for an active task instance slot (limit %d) was cancelled: %w",
				limits.MaxActiveTeamSessions, ctx.Err())
		case <-timer.C:
		}
	}
}

// no-tool-call failure rule must not treat the same way.
func teamDeclaresTools(defs *types.Definitions, bindingID string) bool {
	binding, ok := defs.Flow.Teams[bindingID]
	if !ok {
		return false
	}
	team, ok := defs.Teams[binding.TeamID]
	if !ok {
		return false
	}
	// A Team with no calls at all is a configuration error, not evidence that
	// it is answer-only. Keeping the old failure there avoids weakening the
	// guard for the case it was written for.
	if len(team.Calls) == 0 {
		return true
	}
	for _, call := range team.Calls {
		if call.Type != types.CallAgent {
			continue
		}
		agent, ok := defs.Agents[call.AgentID]
		if !ok {
			continue
		}
		if len(agent.Tools.Builtin) > 0 || len(agent.Tools.Custom) > 0 || len(agent.Tools.MCP) > 0 {
			return true
		}
	}
	return false
}
