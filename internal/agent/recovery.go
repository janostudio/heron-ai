package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// CheckpointRecoveryReport describes the checkpoint states found during
// process startup. Startup recovery never resumes an LLM call implicitly;
// it only validates pending pointers and lets the caller resume explicitly.
type CheckpointRecoveryReport struct {
	Total        int
	WaitingInput int
	WaitingTool  int
	ReadyTasks   int
	Pruned       int
	Failed       []string
	Orphaned     []string
}

// CheckpointPruneOptions lets startup recovery delete checkpoints that no
// longer have a resume path while it already has the list in hand: those of
// obsolete sessions, and non-waiting leftovers older than MaxAge.
type CheckpointPruneOptions struct {
	ObsoleteSession func(flowSessionID string) bool
	MaxAge          time.Duration
	Now             time.Time
}

func RecoverCheckpoints(
	ctx context.Context,
	checkpoints types.AgentCheckpointStore,
	tasks types.ToolTaskStore,
	prune ...CheckpointPruneOptions,
) (CheckpointRecoveryReport, error) {
	var report CheckpointRecoveryReport
	if checkpoints == nil {
		return report, errors.New("checkpoint store is not configured")
	}
	items, err := checkpoints.List(ctx)
	if err != nil {
		return report, err
	}
	report.Total = len(items)

	var pruneOpts *CheckpointPruneOptions
	if len(prune) > 0 {
		pruneOpts = &prune[0]
	}
	for _, checkpoint := range items {
		if pruneOpts != nil {
			now := pruneOpts.Now
			if now.IsZero() {
				now = time.Now().UTC()
			}
			obsolete := pruneOpts.ObsoleteSession != nil && checkpoint.FlowSessionID != "" && pruneOpts.ObsoleteSession(checkpoint.FlowSessionID)
			stale := pruneOpts.MaxAge > 0 && !isWaitingTurnStatus(checkpoint.Status) && now.Sub(checkpoint.UpdatedAt) > pruneOpts.MaxAge
			if obsolete || stale {
				if err := checkpoints.Delete(ctx, checkpoint.ID); err != nil {
					return report, err
				}
				report.Pruned++
				continue
			}
		}
		switch checkpoint.Status {
		case types.TurnWaitingInput:
			report.WaitingInput++
		case types.TurnWaitingTool:
			report.WaitingTool++
			if checkpoint.PendingTool == nil || checkpoint.PendingTool.TaskID == "" {
				checkpoint.Status = types.TurnFailed
				checkpoint.Error = "waiting_tool checkpoint has no pending task"
				if err := checkpoints.Save(ctx, checkpoint); err != nil {
					return report, err
				}
				report.Failed = append(report.Failed, checkpoint.ID)
				continue
			}
			if tasks == nil {
				return report, errors.New("tool task store is not configured")
			}
			task, taskErr := tasks.Load(ctx, checkpoint.PendingTool.TaskID)
			if taskErr != nil {
				if errors.Is(taskErr, ErrToolTaskNotFound) {
					checkpoint.Status = types.TurnFailed
					checkpoint.Error = fmt.Sprintf("pending Tool task %q was not found", checkpoint.PendingTool.TaskID)
					if err := checkpoints.Save(ctx, checkpoint); err != nil {
						return report, err
					}
					report.Orphaned = append(report.Orphaned, checkpoint.ID)
					continue
				}
				return report, taskErr
			}
			if task.Status == types.ToolTaskCompleted {
				report.ReadyTasks++
			}
		}
	}
	return report, nil
}

// PruneStaleCheckpoints removes checkpoints that no longer have a resume path:
// every checkpoint belonging to an obsolete session (gone or archived), and
// non-waiting leftovers older than maxAge. Waiting checkpoints on live
// sessions are kept: the next request resumes from them.
func PruneStaleCheckpoints(
	ctx context.Context,
	checkpoints types.AgentCheckpointStore,
	obsoleteSession func(flowSessionID string) bool,
	maxAge time.Duration,
	now time.Time,
) (int, error) {
	if checkpoints == nil {
		return 0, nil
	}
	items, err := checkpoints.List(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, checkpoint := range items {
		obsolete := obsoleteSession != nil && checkpoint.FlowSessionID != "" && obsoleteSession(checkpoint.FlowSessionID)
		stale := maxAge > 0 && !isWaitingTurnStatus(checkpoint.Status) && now.Sub(checkpoint.UpdatedAt) > maxAge
		if !obsolete && !stale {
			continue
		}
		if err := checkpoints.Delete(ctx, checkpoint.ID); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func isWaitingTurnStatus(status types.TurnStatus) bool {
	switch status {
	case types.TurnWaitingInput, types.TurnWaitingTool, types.TurnWaitingApproval:
		return true
	default:
		return false
	}
}
