package flow

import (
	"context"
	"strings"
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
	// callerTurnPollInterval is how often the wait first re-reads the caller's
	// records and events. Each read replays the session's event log, so the
	// wait backs off up to callerTurnPollMaxInterval instead of polling at a
	// fixed rate for the whole window.
	callerTurnPollInterval = time.Second
	// callerTurnPollMaxInterval caps the backoff of the dispatch wait poll.
	callerTurnPollMaxInterval = 10 * time.Second
)

// waitForCallerTurn holds a dispatch until the calling Team has published its
// output record, when, and only when, one of the callee's command calls
// interpolates that record.
//
// A command call renders its records into the environment before any agent
// runs, so a dispatch that arrives mid-turn resolves the placeholder against
// nothing and fails with "record not found among call inputs" — an error that
// names the placeholder and not the timing that produced it. Waiting for the
// record is what makes such a call satisfiable. Every other dispatch runs
// immediately: an agent call that misses a record simply reads one input less,
// so the fire-and-forget hand-off is unchanged for it.
//
// The condition is the record itself, not the caller's instance status: a
// shared coordinator runs several turns on one instance, and a turn that ends
// while another is still working writes "completed" for the instance. Keying on
// the status made the wait skip exactly when the caller was mid-turn.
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
	output := callerOutputRecord(defs, spec.CallerTeam)
	if output == "" || !calleeCommandReadsRecord(defs, binding, output) {
		return
	}
	since := spec.DispatchedAt
	if since.IsZero() {
		since = time.Now().UTC()
	}
	callerTurnID := teamTurnIDOf(spec.AgentTurnID)
	if r.recordPublishedSince(ctx, sessionID, output, since) {
		return
	}
	if r.callerTurnEnded(ctx, sessionID, callerTurnID) {
		logging.Info("dispatch skipped waiting: caller turn ended without the record", map[string]any{
			"flow_session_id": sessionID,
			"caller_team":     spec.CallerTeam,
			"team_id":         spec.TeamID,
			"record":          output,
			"caller_turn_id":  callerTurnID,
		})
		return
	}
	logging.Info("dispatch held for caller output record", map[string]any{
		"flow_session_id":      sessionID,
		"caller_team":          spec.CallerTeam,
		"team_id":              spec.TeamID,
		"caller_team_session":  spec.DispatchedBy.TeamSessionID,
		"record":               output,
		"caller_turn_wait_max": callerTurnWaitLimit.String(),
	})
	deadline := time.Now().Add(callerTurnWaitLimit)
	pollInterval := callerTurnPollInterval
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pollInterval):
		}
		if pollInterval < callerTurnPollMaxInterval {
			pollInterval = nextCallerTurnPollInterval(pollInterval)
		}
		if r.recordPublishedSince(ctx, sessionID, output, since) {
			return
		}
		if r.callerTurnEnded(ctx, sessionID, callerTurnID) {
			logging.Info("dispatch resumed: caller turn ended without the record", map[string]any{
				"flow_session_id": sessionID,
				"caller_team":     spec.CallerTeam,
				"team_id":         spec.TeamID,
				"record":          output,
				"caller_turn_id":  callerTurnID,
			})
			return
		}
		if time.Now().After(deadline) {
			logging.Info("dispatch resumed without caller output record", map[string]any{
				"flow_session_id":     sessionID,
				"caller_team":         spec.CallerTeam,
				"team_id":             spec.TeamID,
				"caller_team_session": spec.DispatchedBy.TeamSessionID,
				"record":              output,
				"waited":              callerTurnWaitLimit.String(),
			})
			return
		}
	}
}

// recordPublishedSince reports whether a flow record of that name was published
// at or after since and is still current. A record from an earlier turn answers
// a different task and does not satisfy the wait.
func (r *Runtime) recordPublishedSince(ctx context.Context, sessionID, name string, since time.Time) bool {
	records, err := r.loadHistoricalFlowRecords(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, record := range records {
		if record.Name != name {
			continue
		}
		if !dispatchReadable(record) {
			continue
		}
		if !record.CreatedAt.IsZero() && record.CreatedAt.Before(since) {
			continue
		}
		return true
	}
	return false
}

// dispatchReadable reports whether a record can serve as a dispatch input.
//
// A caller publishes its output as `pending` while the work it handed on is
// still in flight: the line means "waiting for the answer", not "content not
// written yet". The dispatch parameters ride on that same line, so a callee
// that reads them must accept it — refusing pending left every dispatch waiting
// for a record that would only settle to active after the callee returned, and
// a failure would then invalidate it outright.
func dispatchReadable(record types.SharedRecord) bool {
	switch record.Status {
	case "", types.RecordActive, types.RecordPending:
		return true
	}
	return false
}

// promoteDispatchRecords makes the caller's pending output record readable as a
// call input in this dispatch only. The store keeps the pending status: the
// record still means "work in flight" for every other reader.
func promoteDispatchRecords(records []types.SharedRecord, name string, since time.Time) []types.SharedRecord {
	if name == "" || len(records) == 0 {
		return records
	}
	out := make([]types.SharedRecord, len(records))
	copy(out, records)
	for index, record := range out {
		if record.Name != name || record.Status != types.RecordPending {
			continue
		}
		if !record.CreatedAt.IsZero() && record.CreatedAt.Before(since) {
			continue
		}
		out[index].Status = types.RecordActive
	}
	return out
}

// callerTurnEnded reports whether the turn that dispatched this task has ended.
// A turn that ended without publishing its output record never will, so a callee
// waiting on that record has nothing left to wait for — waiting the full window
// only delays the failure and keeps the task exposed to the next restart.
func (r *Runtime) callerTurnEnded(ctx context.Context, sessionID, teamTurnID string) bool {
	if teamTurnID == "" {
		return false
	}
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, event := range events {
		if event.Type == types.EventTeamTurnEnded && event.TeamTurnID == teamTurnID {
			return true
		}
	}
	return false
}

// teamTurnIDOf is the team turn inside an agent turn id ("<team_turn>:<call>").
func teamTurnIDOf(agentTurnID string) string {
	head, _, found := strings.Cut(agentTurnID, ":")
	if !found || !strings.HasPrefix(head, "tt_") {
		return ""
	}
	return head
}

// callerOutputRecord is the record the caller publishes when its turn ends.
func callerOutputRecord(defs *types.Definitions, callerTeam string) string {
	binding, ok := defs.Flow.Teams[callerTeam]
	if !ok {
		return ""
	}
	team, ok := defs.Teams[binding.TeamID]
	if !ok {
		return ""
	}
	return team.Output.Record
}

// calleeCommandReadsRecord reports whether a command call of the callee
// interpolates record. Only a command call turns a missing record into a hard
// failure, so only it is worth waiting for.
func calleeCommandReadsRecord(defs *types.Definitions, binding types.FlowTeamBinding, record string) bool {
	callee, ok := defs.Teams[binding.TeamID]
	if !ok {
		return false
	}
	return callee.CommandCallReadsRecord(record)
}

// nextCallerTurnPollInterval doubles a poll interval up to the cap.
func nextCallerTurnPollInterval(current time.Duration) time.Duration {
	next := current * 2
	if next > callerTurnPollMaxInterval {
		return callerTurnPollMaxInterval
	}
	return next
}
