package flow

import (
	"context"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// fireCronOccurrence runs one claimed occurrence: it takes the claim, checks
// the cron's dedicated session, and starts one FlowTurn at the target Team.
//
// The occurrence is claimed with O_EXCL before anything visible happens. A
// process that dies mid-turn therefore leaves a claim behind, which is what
// keeps a restart from replaying the same occurrence.
func (r *Runtime) fireCronOccurrence(ctx context.Context, defs *types.Definitions, spec types.CronSpec, scheduledFor time.Time, leaderToken string) {
	if defs == nil {
		return
	}
	now := time.Now().UTC()
	if !r.cronLeadershipHeld(leaderToken) {
		return
	}
	claimed, err := r.claimCronOccurrence(spec.ID, scheduledFor)
	if err != nil {
		logging.Error("cron claim failed", map[string]any{"cron_id": spec.ID, "error": err.Error()})
		r.updateCronState(spec.ID, func(st *cronRuntimeState) {
			st.LastStatus = "failed"
			st.LastError = "claim: " + err.Error()
		})
		return
	}
	if !claimed {
		return
	}
	metrics.Inc(metricCronFires)
	scheduledStr := scheduledFor.UTC().Format(time.RFC3339)
	r.updateCronState(spec.ID, func(st *cronRuntimeState) {
		st.LastStatus = "firing"
		st.LastScheduledFor = scheduledStr
		st.LastError = ""
	})

	sessionID := r.cronSessionID(spec.ID)
	if sessionID == "" {
		created, createErr := r.CreateSessionWithSource(ctx, defs.Flow.ID, "cron", spec.ID)
		if createErr != nil {
			r.failCronOccurrence(spec.ID, scheduledFor, createErr)
			return
		}
		sessionID = created.ID
		r.updateCronState(spec.ID, func(st *cronRuntimeState) { st.SessionID = sessionID })
	}

	unlock := r.resumeLock(sessionID)
	defer unlock()

	session, loadErr := r.loadSession(ctx, sessionID)
	replaced := false
	if loadErr == nil {
		switch session.Status {
		case types.SessionRunning, types.SessionWaitingTool, types.SessionWaitingApproval:
			// A per-second cron against a long turn skips once per second; the
			// state file only needs the transition into "skipped", not one write
			// per beat.
			previousStatus, _ := r.cronStateSnapshot(spec.ID)
			if previousStatus != "skipped" {
				r.recordCronEvent(ctx, sessionID, types.EventCronSkipped, map[string]any{
					"cron_id":       spec.ID,
					"scheduled_for": scheduledStr,
					"reason":        "previous turn still running",
				})
				r.updateCronState(spec.ID, func(st *cronRuntimeState) {
					st.LastStatus = "skipped"
					st.LastScheduledFor = scheduledStr
					st.LastError = "previous turn still running"
				})
			}
			return
		case types.SessionFailed, types.SessionCancelled, types.SessionClosed:
			loadErr = errCronSessionTerminal
		}
	}
	if loadErr != nil {
		created, createErr := r.CreateSessionWithSource(ctx, defs.Flow.ID, "cron", spec.ID)
		if createErr != nil {
			r.failCronOccurrence(spec.ID, scheduledFor, createErr)
			return
		}
		session = created
		sessionID = created.ID
		r.updateCronState(spec.ID, func(st *cronRuntimeState) { st.SessionID = sessionID })
		replaced = true
	}
	if replaced {
		r.recordCronEvent(ctx, session.ID, types.EventCronSessionReplaced, map[string]any{
			"cron_id": spec.ID,
			"reason":  "previous cron session ended or was missing",
		})
	}

	r.recordCronEvent(ctx, session.ID, types.EventCronClaimed, map[string]any{
		"cron_id":       spec.ID,
		"scheduled_for": scheduledStr,
		"fired_at":      now.Format(time.RFC3339),
		"expr":          spec.Expr,
	})

	target := strings.TrimSpace(spec.Team)
	if target == "" {
		target = defs.Flow.EntryTeamID
	}
	trigger := &types.TriggerInfo{
		Kind:    "schedule",
		Source:  "cron",
		EventID: cronClaimName(spec.ID, scheduledFor),
		FiredAt: now.Format(time.RFC3339),
	}
	blocks := cronBlocks(spec, scheduledFor, now)
	result, turnErr := r.runTurnWithOrigin(ctx, defs, session, "", blocks,
		[]activation{{teamID: target, force: true, trigger: trigger}},
		turnOriginSchedule, time.Time{}, nil, nil)

	status := "ok"
	errMsg := ""
	if turnErr != nil {
		status = "failed"
		errMsg = turnErr.Error()
	}
	turnID := ""
	if result.Turn.ID != "" {
		turnID = result.Turn.ID
	}
	r.recordCronEvent(ctx, session.ID, types.EventCronCompleted, map[string]any{
		"cron_id":       spec.ID,
		"scheduled_for": scheduledStr,
		"status":        status,
		"error":         errMsg,
		"turn_id":       turnID,
	})
	r.updateCronState(spec.ID, func(st *cronRuntimeState) {
		st.LastStatus = status
		st.LastError = errMsg
		st.LastFiredAt = time.Now().UTC().Format(time.RFC3339)
	})
	r.pruneCronClaims(spec.ID)
}

var errCronSessionTerminal = cronSessionError("previous cron session ended")

type cronSessionError string

func (e cronSessionError) Error() string { return string(e) }

func (r *Runtime) failCronOccurrence(id string, scheduledFor time.Time, err error) {
	logging.Error("cron occurrence failed", map[string]any{"cron_id": id, "error": err.Error()})
	r.updateCronState(id, func(st *cronRuntimeState) {
		st.LastStatus = "failed"
		st.LastError = err.Error()
		st.LastScheduledFor = scheduledFor.UTC().Format(time.RFC3339)
		st.LastFiredAt = time.Now().UTC().Format(time.RFC3339)
	})
}

// cronNextAfter exposes the next-occurrence computation for tests without a
// running scheduler.
func cronNextAfter(spec types.CronSpec, after time.Time) (time.Time, bool) {
	next, ok := spec.NextFire(after)
	if !ok {
		return time.Time{}, false
	}
	return next.UTC(), true
}
