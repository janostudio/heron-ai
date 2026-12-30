package flow

import (
	"context"

	"fmt"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/slotyield"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func (r *Runtime) acquireTeamSlot(ctx context.Context, sessionID, teamID string, seq int) error {
	if r.tryMarkTeamBusySeq(sessionID, teamID, seq) {
		return nil
	}
	waitStarted := time.Now()
	recordWait := func() {
		metrics.Add(metricTeamSlotWaitMS, time.Since(waitStarted).Milliseconds())
		metrics.Inc(metricTeamSlotWaitCount)
	}
	poll := time.NewTicker(teamSlotPollInterval)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			recordWait()
			return ctx.Err()
		case <-poll.C:
			if r.tryMarkTeamBusySeq(sessionID, teamID, seq) {
				recordWait()
				return nil
			}
		}
	}
}

// awaitTeamSettlement waits until the callee stops dispatching and returns what
// it finally concluded.
//
// The callee's follow-up turns are started by the result callback, not by this
// goroutine, so there is nothing to join on: poll the callee's own pending calls
// and read its last conclusion from the event stream when they clear.
//
// There is no wall-clock bound on this wait. A deadline here is a guess about
// how long the downstream work takes, and a wrong guess does not fail loudly —
// it hands the caller the callee's "still working" receipt as if it were the
// answer. The wait ends when the conclusion lands or when ctx is cancelled.
func (r *Runtime) awaitTeamSettlement(ctx context.Context, sessionID, teamID string) *types.TeamCallOutcome {
	// What the callee had said before we started waiting. Clearing its pending
	// call is not enough: that happens the instant the downstream task finishes,
	// and the callee still has to run the turn that concludes. Comparing against
	// this baseline is how we tell "it answered" from "it is about to answer".
	baseline, baselineSeq, _ := r.lastTeamReplyEvent(ctx, sessionID, teamID)
	interval := teamSettlePollInterval
	for {
		// This dispatch's own round is over; it is only waiting for downstream
		// to settle. If a task queued behind it can take the instance slot, hand
		// it over and stop waiting: a message that arrived mid-flight must not
		// wait for the whole downstream chain, and the next conclusion belongs
		// to that task, not to this dispatch. Checked every poll because the
		// queued task may arrive after the wait started.
		if yield := slotyield.From(ctx); yield != nil && yield() {
			logging.Info("team call settlement wait yielded to queued task", map[string]any{
				"flow_session_id": sessionID,
				"team_id":         teamID,
			})
			// A distinct status keeps the receipt distinguishable from a
			// conclusion: the caller must not treat the callee's own round
			// reply as the settled answer.
			return &types.TeamCallOutcome{Status: "dispatched", Reply: baseline}
		}
		if !r.hasPendingTeamCallFrom(ctx, sessionID, teamID) {
			reply, seq, ok := r.lastTeamReplyEvent(ctx, sessionID, teamID)
			if ok && (reply != baseline || seq > baselineSeq) {
				return &types.TeamCallOutcome{Status: "done", Reply: reply}
			}
			if !ok && baseline == "" {
				return nil
			}
			// Pending cleared but the conclusion has not landed yet: the callee
			// is running its follow-up turn. Keep waiting instead of handing back
			// the dispatch receipt. The conclusion is imminent now, so check at
			// the initial rate rather than the backed-off one.
			interval = teamSettlePollInterval
		}
		select {
		case <-ctx.Done():
			logging.Info("team call wait cancelled", map[string]any{
				"flow_session_id": sessionID,
				"team_id":         teamID,
			})
			return nil
		case <-time.After(interval):
		}
		if interval < teamSettlePollMaxInterval {
			interval *= 2
			if interval > teamSettlePollMaxInterval {
				interval = teamSettlePollMaxInterval
			}
		}
	}
}

// pendingCallIDs lists the calls this Team dispatched that have not come back,
// keyed by the call that dispatched them. A call id is what a record carries, so
// this is the granularity a progress line needs: one Team may hold a finished
// call and a dispatched one at the same time, and only the second is a progress
// line (fs_sample_session).
func (r *Runtime) pendingCallIDs(ctx context.Context, sessionID, callerTeam string) map[string]bool {
	pending := make(map[string]bool)
	if r.tasks == nil || sessionID == "" {
		return pending
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return pending
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if caller, _ := task.Arguments["caller_team"].(string); caller != callerTeam {
			continue
		}
		callID, _ := task.Arguments["call_id"].(string)
		pending[callID] = true
	}
	return pending
}

// callIsPending answers whether a record produced by this call is still waiting
// for the work behind it. An empty call id falls back to "this Team has
// something in flight": records written before call ids were stored carry none,
// and reading them as conclusions is the mistake this exists to prevent.
func callIsPending(pending map[string]bool, callID string) bool {
	if len(pending) == 0 {
		return false
	}
	if callID == "" {
		return true
	}
	return pending[callID]
}

// hasPendingTeamCallFrom reports whether this Team still has a call in flight.
func (r *Runtime) hasPendingTeamCallFrom(ctx context.Context, sessionID, callerTeam string) bool {
	return len(r.pendingCallIDs(ctx, sessionID, callerTeam)) > 0
}

// hasPendingTeamCallSince reports whether the Team still has a call in flight
// that was started at or after since. An empty since means every pending call
// counts.
func (r *Runtime) hasPendingTeamCallSince(ctx context.Context, sessionID, callerTeam string, since time.Time) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if caller, _ := task.Arguments["caller_team"].(string); caller != callerTeam {
			continue
		}
		if !since.IsZero() && !task.CreatedAt.IsZero() && task.CreatedAt.Before(since) {
			continue
		}
		return true
	}
	return false
}

// lastTeamReplyEvent reads the Team's most recent conclusion from the event
// stream together with the sequence of the event that carried it. The sequence
// is what tells "a new conclusion landed" even when the text repeats the
// previous one: a callee that answers in the same words twice would otherwise
// look like it never answered at all.
//
// The conclusion is the team turn's own event (session.team_turn.ended, carried
// under team_result.reply). session.turn.ended is the flow turn's event and
// belongs to the team that drove that turn, so reading it matched the caller's
// reply and never saw the callee conclude; records written before the team
// turn event existed are still read when they name the Team.
func (r *Runtime) lastTeamReplyEvent(ctx context.Context, sessionID, teamID string) (string, int64, bool) {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return "", 0, false
	}
	reply := ""
	seq := int64(0)
	for _, event := range events {
		text := ""
		switch event.Type {
		case types.EventTeamTurnEnded:
			if event.TeamID != teamID {
				continue
			}
			if value, ok := mailboxResultReply(event.Payload); ok {
				text = value
			} else {
				text = payloadString(event.Payload, "reply")
			}
		case types.EventFlowTurnEnded:
			if event.TeamID == "" || event.TeamID != teamID {
				continue
			}
			text = payloadString(event.Payload, "reply")
		default:
			continue
		}
		if strings.TrimSpace(text) != "" {
			reply = text
			seq = event.Seq
		}
	}
	return reply, seq, reply != ""
}

// lastTeamReply reads the Team's most recent conclusion from the event stream.
func (r *Runtime) lastTeamReply(ctx context.Context, sessionID, teamID string) (string, bool) {
	reply, _, ok := r.lastTeamReplyEvent(ctx, sessionID, teamID)
	return reply, ok
}

// logTeamCallFrame records one step of a call's lifecycle.
//
// The settle-wait is invisible from the outside: a caller cannot tell "the
// callee is still working" from "the callee answered immediately". Without these
// lines the only way to diagnose it is to guess and re-run a four-minute
// conversation.
func logTeamCallFrame(event, caller, callee string, extra map[string]any) {
	fields := map[string]any{"caller": caller, "callee": callee}
	for key, value := range extra {
		fields[key] = value
	}
	logging.Info(event, fields)
}

// totalToolCalls counts the tool calls a Team made across its calls.
func totalToolCalls(result types.TeamTurnResult) int {
	total := 0
	for _, call := range result.CallResults {
		total += call.ToolCalls
	}
	return total
}

// firstCallFailure names the first call that failed, in call-id order so the
// same run always reports the same one. A batch whose calls failed before any
// agent ran leaves no reply to explain itself, and the failed call's error is
// the only thing that says why.
func firstCallFailure(results map[string]types.CallResult) string {
	ids := make([]string, 0, len(results))
	for id := range results {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := strings.TrimSpace(results[id].Error); err != "" {
			return fmt.Sprintf("call %q: %s", id, err)
		}
	}
	return ""
}

// teamDeclaresTools reports whether any agent call of the given flow binding
// declares at least one tool. It is what separates "an execution team that said
// something instead of working" from "a team whose job is to answer", which the
// taskDispatch is the resolved identity of one isolated dispatch: which
// instance runs it, and how many rounds it has already taken.
