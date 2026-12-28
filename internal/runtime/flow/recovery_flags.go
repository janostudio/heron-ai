package flow

import (
	"context"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// toolTaskSnapshot is one read of the durable task store shared by every
// session of a batch: the task list is read once, and a task a session names
// is loaded at most once. A nil snapshot means "read the store directly".
type toolTaskSnapshot struct {
	loaded bool
	tasks  []types.ToolTask
	loads  map[string]taskLoad
}

type taskLoad struct {
	task *types.ToolTask
	err  error
}

// listTasks answers the task list from the snapshot when there is one; without
// a snapshot it reads the store, which is what a single-session read does.
func (r *Runtime) listTasks(ctx context.Context, snapshot *toolTaskSnapshot) ([]types.ToolTask, error) {
	if snapshot != nil && snapshot.loaded {
		return snapshot.tasks, nil
	}
	if r.tasks == nil {
		return nil, nil
	}
	return r.tasks.List(ctx)
}

// loadTask answers one task from the snapshot, caching the answer so two
// sessions waiting on the same task do not read it twice.
func (r *Runtime) loadTask(ctx context.Context, snapshot *toolTaskSnapshot, id string) (*types.ToolTask, error) {
	if snapshot == nil {
		return r.tasks.Load(ctx, id)
	}
	if snapshot.loads == nil {
		snapshot.loads = make(map[string]taskLoad)
	}
	if cached, ok := snapshot.loads[id]; ok {
		return cached.task, cached.err
	}
	var (
		task *types.ToolTask
		err  error
	)
	if r.tasks != nil {
		task, err = r.tasks.Load(ctx, id)
	}
	snapshot.loads[id] = taskLoad{task: task, err: err}
	return task, err
}

// DerivedRecoverySource answers the batch recovery question from persisted
// derived state when that state is fresh. Sessions it cannot answer keep the
// live replay fold, so the index accelerates the common case without becoming
// the only answer.
type DerivedRecoverySource interface {
	RecoveryFlags(sessionIDs []string) map[string]types.RecoveryFlag
}

// SetDerivedRecoverySource registers the optional derived-state source.
func (r *Runtime) SetDerivedRecoverySource(source DerivedRecoverySource) {
	r.derivedRecovery = source
}

// RecoveryFlags answers the recovery question for a whole list of sessions in
// one pass: the durable task list is read once, the process's running state is
// read once, and each session is answered from the derived index when it can,
// otherwise by replaying it once.
//
// It is the batch form of RecoveryStatus and keeps its two meanings: a session
// this process is running reports Running (and is NOT interrupted — its started
// event has no completion only because it has not finished yet), and any other
// session reports the executions a previous run left unfinished.
func (r *Runtime) RecoveryFlags(ctx context.Context, sessionIDs []string) map[string]types.RecoveryFlag {
	out := make(map[string]types.RecoveryFlag, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return out
	}
	snapshot := r.readToolTaskSnapshot(ctx)
	busy := r.busySessionsWith(ctx, sessionIDs, snapshot)
	pending := make([]string, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		if sessionID == "" {
			continue
		}
		if busy[sessionID] {
			out[sessionID] = types.RecoveryFlag{Running: true}
			continue
		}
		pending = append(pending, sessionID)
	}
	if r.derivedRecovery != nil && len(pending) > 0 {
		derived := r.derivedRecovery.RecoveryFlags(pending)
		remaining := make([]string, 0, len(pending))
		for _, sessionID := range pending {
			if flag, ok := derived[sessionID]; ok {
				out[sessionID] = flag
				continue
			}
			remaining = append(remaining, sessionID)
		}
		pending = remaining
	}
	for _, sessionID := range pending {
		flag, ok := r.recoveryFlagFor(ctx, sessionID, snapshot)
		if !ok {
			continue
		}
		out[sessionID] = flag
	}
	return out
}

func (r *Runtime) readToolTaskSnapshot(ctx context.Context) *toolTaskSnapshot {
	snapshot := &toolTaskSnapshot{}
	if r.tasks == nil {
		return snapshot
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return snapshot
	}
	snapshot.loaded = true
	snapshot.tasks = tasks
	return snapshot
}

// recoveryFlagFor folds one session the way RecoveryStatus does, on the replay
// it already read: the session's own state comes from that replay, so a
// session is not read twice for one flag.
func (r *Runtime) recoveryFlagFor(ctx context.Context, sessionID string, snapshot *toolTaskSnapshot) (types.RecoveryFlag, bool) {
	if r.sessions == nil {
		return types.RecoveryFlag{}, false
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return types.RecoveryFlag{}, false
	}
	session, err := flowSessionFromReplay(sessionID, replay)
	if err != nil {
		return types.RecoveryFlag{}, false
	}
	_, interrupted, _ := r.foldRecoverySnapshot(ctx, sessionID, replay.LastSeq, replay.Events, session, snapshot)
	return types.RecoveryFlag{Interrupted: len(interrupted) > 0, Count: len(interrupted)}, true
}
