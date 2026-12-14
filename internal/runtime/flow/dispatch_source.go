package flow

import (
	"context"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	// callerTurnWaitLimit bounds how long a dispatch waits for the caller's turn
	// to end. A caller that never ends it — one blocked on a Collect for this
	// very callee — must not park the task forever, so the wait gives up and the
	// dispatch runs against whatever records exist. The bound matches the settle
	// limit: a coordinator that dispatches first and keeps working is the normal
	// shape, and its turn is the thing being waited for.
	callerTurnWaitLimit = 5 * time.Minute
	// callerTurnPollInterval is how often the wait re-reads the caller's
	// instance status. The read replays the session's events, so it is not
	// something to do on a tight loop.
	callerTurnPollInterval = time.Second
)

// waitForCallerTurn holds a dispatch until the calling Team's turn has ended
// when, and only when, one of the callee's command calls interpolates the
// caller's own output record.
//
// A Team publishes its output record when its turn ends. A command call
// dispatched mid-turn therefore resolves the placeholder against nothing and
// fails before any agent runs — "record not found among call inputs", an error
// that names the placeholder and not the timing that produced it. Waiting for
// the boundary is what makes such a call satisfiable. Every other dispatch runs
// immediately: an agent call that misses a record simply reads one input less,
// so the fire-and-forget hand-off is unchanged for it.
func (r *Runtime) waitForCallerTurn(
	ctx context.Context,
	sessionID string,
	defs *types.Definitions,
	spec types.TeamCallSpec,
	binding types.FlowTeamBinding,
) {
	if spec.DispatchedBy == nil || spec.DispatchedBy.TeamSessionID == "" {
		return
	}
	if !commandCallReadsCallerOutput(defs, spec.CallerTeam, binding) {
		return
	}
	callerSessionID := spec.DispatchedBy.TeamSessionID
	if !r.teamSessionRunning(ctx, sessionID, callerSessionID) {
		return
	}
	logging.Info("dispatch held for caller turn", map[string]any{
		"flow_session_id":      sessionID,
		"caller_team":          spec.CallerTeam,
		"team_id":              spec.TeamID,
		"caller_team_session":  callerSessionID,
		"caller_turn_wait_max": callerTurnWaitLimit.String(),
	})
	deadline := time.Now().Add(callerTurnWaitLimit)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(callerTurnPollInterval):
		}
		if !r.teamSessionRunning(ctx, sessionID, callerSessionID) {
			return
		}
		if time.Now().After(deadline) {
			logging.Info("dispatch resumed without caller turn boundary", map[string]any{
				"flow_session_id":     sessionID,
				"caller_team":         spec.CallerTeam,
				"team_id":             spec.TeamID,
				"caller_team_session": callerSessionID,
				"waited":              callerTurnWaitLimit.String(),
			})
			return
		}
	}
}

// teamSessionRunning reports whether one Team instance still has a turn in
// flight. An instance that has never been recorded reads as not running: the
// caller is gone and there is nothing to wait for.
func (r *Runtime) teamSessionRunning(ctx context.Context, sessionID, teamSessionID string) bool {
	instances, err := r.loadTeamInstances(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, list := range instances {
		for _, instance := range list {
			if instance.ID == teamSessionID {
				return instance.Status == types.SessionRunning
			}
		}
	}
	return false
}

// commandCallReadsCallerOutput reports whether a command call of the callee
// interpolates the caller's output record. Only a command call turns a missing
// record into a hard failure, so only it is worth waiting for.
func commandCallReadsCallerOutput(defs *types.Definitions, callerTeam string, binding types.FlowTeamBinding) bool {
	callerBinding, ok := defs.Flow.Teams[callerTeam]
	if !ok {
		return false
	}
	caller, ok := defs.Teams[callerBinding.TeamID]
	if !ok {
		return false
	}
	callee, ok := defs.Teams[binding.TeamID]
	if !ok {
		return false
	}
	return callee.CommandCallReadsRecord(caller.Output.Record)
}
