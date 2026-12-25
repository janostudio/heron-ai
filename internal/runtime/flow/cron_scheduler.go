package flow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// StartCronSchedulerAsync starts the cron loop in the background, at most
// once. It is a no-op when no cron root was injected: a runtime that does not
// know its workspace has nowhere to put the leader lock.
func (r *Runtime) StartCronSchedulerAsync() {
	if r == nil || strings.TrimSpace(r.cronRoot) == "" {
		return
	}
	r.cronOnce.Do(func() {
		if r.cronSignal == nil {
			r.cronSignal = make(chan struct{}, 1)
		}
		r.cronDone = make(chan struct{})
		go func() {
			defer close(r.cronDone)
			r.runCronScheduler(r.lifecycleContext())
		}()
	})
}

// runCronScheduler is the workspace's single scheduling loop.
//
// Only the process that wins leader.lock runs it. It keeps one timer for the
// earliest next occurrence among the enabled crons, recomputes on a reload
// signal, and re-reads the definitions on every wake so a cron added through a
// reload is picked up without a restart.
func (r *Runtime) runCronScheduler(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		leader, err := r.acquireCronLeader(time.Now().UTC())
		if err != nil {
			// A fast restart finds the previous process's lock still inside its
			// lease. Wait the lease out and try again instead of giving up for
			// the lifetime of the process: after a crash or a restart nobody
			// else would ever take over.
			select {
			case <-ctx.Done():
				return
			case <-time.After(cronLeaderRetry):
			}
			continue
		}
		r.runCronLeadership(ctx, leader)
	}
}

// runCronLeadership runs the scheduling loop while this process holds the
// leader lock. It returns when the context ends or the lock is no longer ours,
// and the caller tries to acquire again.
func (r *Runtime) runCronLeadership(ctx context.Context, leader *cronLeaderInfo) {
	leaderCtx, cancelLeader := context.WithCancel(ctx)
	defer cancelLeader()
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		r.heartbeatCronLeader(leaderCtx, leader, cancelLeader)
	}()
	defer func() {
		cancelLeader()
		<-heartbeatDone
	}()
	logging.Info("cron scheduler started", map[string]any{"pid": leader.PID})
	metrics.Set(metricCronLeaderHeld, 1)
	defer metrics.Set(metricCronLeaderHeld, 0)

	// Any occurrence whose planned time passed while no engine was running, or
	// whose claim was left behind by a crash, is recorded as missed once: a
	// restart never replays it.
	var startupDefs *types.Definitions
	if r.definitions != nil {
		startupDefs = r.definitions.Snapshot()
	}
	r.recordStartupCronMisses(startupDefs, time.Now().UTC())

	nexts := make(map[string]time.Time)
	signatures := make(map[string]string)

	for {
		select {
		case <-ctx.Done():
			return
		case <-leaderCtx.Done():
			return
		default:
		}
		if !r.cronLeadershipHeld(leader.Token) {
			logging.Info("cron scheduler lost leadership", nil)
			return
		}

		var defs *types.Definitions
		if r.definitions != nil {
			defs = r.definitions.Snapshot()
		}
		now := time.Now().UTC()
		var due []cronDueOccurrence
		if defs != nil {
			for _, spec := range defs.Crons {
				sig := strings.TrimSpace(spec.Expr) + "|" + strings.TrimSpace(spec.Timezone)
				if !spec.IsEnabled() {
					delete(nexts, spec.ID)
					delete(signatures, spec.ID)
					continue
				}
				if signatures[spec.ID] != sig {
					signatures[spec.ID] = sig
					next, ok := spec.NextFire(now)
					if !ok {
						delete(nexts, spec.ID)
						continue
					}
					nexts[spec.ID] = next.UTC()
					nextUTC := next.UTC()
					r.updateCronState(spec.ID, func(st *cronRuntimeState) {
						st.NextFireAt = nextUTC.Format(time.RFC3339)
					})
				}
				next, ok := nexts[spec.ID]
				if !ok {
					continue
				}
				if !next.After(now) {
					due = append(due, cronDueOccurrence{spec: spec, scheduledFor: next})
				}
			}
		}

		for _, item := range due {
			spec := item.spec
			// Advance before firing so the loop never picks the same occurrence
			// twice, even while the fired turn keeps running for minutes.
			if next, ok := spec.NextFire(now); ok {
				nexts[spec.ID] = next.UTC()
				nextUTC := next.UTC()
				r.updateCronState(spec.ID, func(st *cronRuntimeState) {
					st.NextFireAt = nextUTC.Format(time.RFC3339)
				})
			} else {
				delete(nexts, spec.ID)
			}
			scheduledFor := item.scheduledFor
			defsSnapshot := defs
			token := leader.Token
			go r.fireCronOccurrence(ctx, defsSnapshot, spec, scheduledFor, token)
		}
		if len(due) > 0 {
			continue
		}

		wait := cronMaxSleep
		var earliest time.Time
		found := false
		for _, next := range nexts {
			if !found || next.Before(earliest) {
				earliest = next
				found = true
			}
		}
		if found {
			metrics.Set(metricCronNextFire, earliest.Unix())
		} else {
			metrics.Set(metricCronNextFire, 0)
		}
		if found {
			until := time.Until(earliest)
			if until <= 0 {
				continue
			}
			if until < wait {
				wait = until
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-leaderCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-r.cronSignal:
			timer.Stop()
		}
	}
}

type cronDueOccurrence struct {
	spec         types.CronSpec
	scheduledFor time.Time
}

// recordStartupCronMisses compares the persisted next_fire_at of each enabled
// cron against now. An occurrence that fell due with no claim is engine_down;
// one with a claim but no terminal status was crashed_during_fire. Either way
// the occurrence is spent and the scheduler moves on to the next future one.
func (r *Runtime) recordStartupCronMisses(defs *types.Definitions, now time.Time) {
	if defs == nil {
		return
	}
	for _, spec := range defs.Crons {
		if !spec.IsEnabled() {
			continue
		}
		r.cronMu.Lock()
		r.loadCronStateLocked()
		state := r.cronState.Crons[spec.ID]
		var nextFire, status, sessionID string
		if state != nil {
			nextFire, status, sessionID = state.NextFireAt, state.LastStatus, state.SessionID
		}
		r.cronMu.Unlock()
		if nextFire == "" {
			continue
		}
		planned, err := time.Parse(time.RFC3339, nextFire)
		if err != nil || planned.After(now) {
			continue
		}
		claimed := cronClaimExists(r.cronClaimsDir(), spec.ID, planned)
		if claimed && status != "firing" {
			continue // that occurrence already has an outcome
		}
		reason := "engine_down"
		if claimed {
			reason = "crashed_during_fire"
		}
		scheduledStr := planned.UTC().Format(time.RFC3339)
		r.recordCronEvent(context.Background(), sessionID, types.EventCronMissed, map[string]any{
			"cron_id":       spec.ID,
			"scheduled_for": scheduledStr,
			"reason":        reason,
		})
		r.updateCronState(spec.ID, func(st *cronRuntimeState) {
			st.LastStatus = "missed"
			st.LastError = reason
			st.LastScheduledFor = scheduledStr
		})
	}
}

func cronClaimExists(dir, id string, scheduledFor time.Time) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, cronClaimName(id, scheduledFor)))
	return err == nil
}
