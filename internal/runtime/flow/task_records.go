package flow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// taskBriefRecord records one direct user task turn's facts (input text, task
// identity, inherited authorization) as a flow record, so the task itself stays
// addressable without copying the text into every downstream dispatch.
func (r *Runtime) taskBriefRecord(turn types.FlowTurn, input string, initial []activation) *types.SharedRecord {
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue || len(initial) != 1 {
		return nil
	}
	act := initial[0]
	if !act.userStarted || !r.isolatedBinding(act.teamID) || act.sessionSeq <= 0 ||
		strings.TrimSpace(act.taskKey) == "" {
		return nil
	}
	taskSessionID := teamSessionID(turn.FlowSessionID, act.teamID, act.sessionSeq)
	data := map[string]any{
		"task_id":   taskSessionID,
		"task_key":  act.taskKey,
		"team_id":   act.teamID,
		"user_text": input,
	}
	if parent := taskParentID(turn.FlowSessionID, act.dispatchedBy); parent != "" {
		data["parent_task_id"] = parent
	}
	if act.authorization != nil {
		data["authorization"] = map[string]any{
			"scopes":     act.authorization.Scopes,
			"source":     act.authorization.Source,
			"granted_by": act.authorization.GrantedBy,
		}
	}
	return &types.SharedRecord{
		RecordID: "task-brief-" + newID("tb"),
		Kind:     "task_brief",
		Name:     "TaskBrief",
		Scope:    types.RecordScopeFlow,
		Producer: types.ProducerRef{
			FlowSessionID: turn.FlowSessionID,
			FlowTurnID:    turn.ID,
			TeamID:        act.teamID,
			TeamSessionID: taskSessionID,
			TaskContextID: act.taskContextID,
		},
		Summary:   truncateRunes(strings.TrimSpace(input), 120),
		Data:      data,
		Status:    types.RecordActive,
		Revision:  1,
		CreatedAt: time.Now().UTC(),
	}
}

// taskSummaryRecord is one bounded milestone note for a task instance: status,
// a short summary, the records it produced and basic metrics. It is published
// only when the flow has opted into direct user continuation, which is the
// mode where a task can finish without its dispatcher being in the path.
func (r *Runtime) taskSummaryRecord(turn types.FlowTurn, execution teamExecution) *types.SharedRecord {
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue {
		return nil
	}
	session := execution.session
	if !session.IsIsolated() || strings.TrimSpace(session.TaskKey) == "" {
		return nil
	}
	result := execution.result
	status := "done"
	switch {
	case result.Error != "" || result.Turn.StopReason == types.StopFailed:
		status = "failed"
	case result.Turn.Awaiting == types.AwaitingApproval:
		status = "need_authorization"
	case result.Turn.Awaiting == types.AwaitingTool || result.Turn.Awaiting == types.AwaitingUser:
		status = "waiting"
	}
	summaryText := strings.TrimSpace(result.Reply)
	// A failed turn's reply may be a completed sibling call's output (e.g. an
	// allow_failure command that replied "skipped"): the caller acting on that
	// summary looks at the wrong problem. The turn error is the failure fact.
	if errText := strings.TrimSpace(result.Error); status == "failed" && errText != "" {
		summaryText = errText
	} else if summaryText == "" {
		summaryText = errText
	}
	artifacts := make([]string, 0, len(result.Records))
	seen := make(map[string]struct{})
	for _, record := range result.Records {
		if record.Name == "" {
			continue
		}
		if _, dup := seen[record.Name]; dup {
			continue
		}
		seen[record.Name] = struct{}{}
		artifacts = append(artifacts, record.Name)
		if len(artifacts) >= 8 {
			break
		}
	}
	durationMS := time.Since(result.Turn.StartedAt).Milliseconds()
	if result.Turn.FinishedAt != nil {
		durationMS = result.Turn.FinishedAt.Sub(result.Turn.StartedAt).Milliseconds()
	}
	data := map[string]any{
		"task_id":   session.ID,
		"task_key":  session.TaskKey,
		"team_id":   session.TeamID,
		"status":    status,
		"summary":   truncateRunes(summaryText, 200),
		"artifacts": artifacts,
		"metrics": map[string]any{
			"duration_ms":    durationMS,
			"dispatch_count": session.DispatchCount,
		},
	}
	if parent := taskParentID(turn.FlowSessionID, session.DispatchedBy); parent != "" {
		data["parent_task_id"] = parent
	}
	return &types.SharedRecord{
		RecordID: "task-summary-" + result.Turn.ID,
		Kind:     "task_summary",
		Name:     "TaskSummary",
		Scope:    types.RecordScopeFlow,
		Producer: types.ProducerRef{
			FlowSessionID: turn.FlowSessionID,
			FlowTurnID:    turn.ID,
			TeamID:        session.TeamID,
			TeamTurnID:    result.Turn.ID,
			TeamSessionID: session.ID,
			TaskContextID: recordTaskContextOf(session),
		},
		Summary:   truncateRunes(fmt.Sprintf("Task %s %s: %s", session.TeamID, status, summaryText), 220),
		Data:      data,
		Status:    types.RecordActive,
		Revision:  1,
		CreatedAt: time.Now().UTC(),
	}
}

// notifyTaskSubscribers wakes the Teams subscribed to an isolated task's
// milestone by posting a bounded result message into their mailbox and
// scheduling a wake. It serves both a person's direct task and a Team-tool
// dispatch; the task's activator is skipped because the dispatch outcome is
// already delivered to it.
func (r *Runtime) notifyTaskSubscribers(
	ctx context.Context,
	session types.FlowSession,
	flowTurn types.FlowTurn,
	execution teamExecution,
	summary types.SharedRecord,
) {
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue || len(defs.Flow.Subscriptions) == 0 {
		return
	}
	status, _ := summary.Data["status"].(string)
	if status == "waiting" {
		return
	}
	text, _ := summary.Data["summary"].(string)
	activator := execution.activation.activator
	if activator == "" {
		activator = execution.activation.callerTeam
	}
	notified := false
	for _, sub := range defs.Flow.Subscriptions {
		subscriber := strings.TrimSpace(sub.Subscriber)
		if subscriber == "" || subscriber == execution.activation.teamID || subscriber == activator {
			continue
		}
		if _, ok := defs.Flow.Teams[subscriber]; !ok {
			continue
		}
		if len(sub.Of) > 0 && !containsString(sub.Of, execution.activation.teamID) {
			continue
		}
		if len(sub.Events) > 0 && !containsString(sub.Events, status) {
			continue
		}
		if r.hasPendingTaskSummary(ctx, session.ID, subscriber, execution.session.ID) {
			continue
		}
		body := fmt.Sprintf("任务 %s（task_key=%s）状态 %s：%s",
			execution.activation.teamID, execution.session.TaskKey, status, text)
		payload := map[string]any{
			"input":        flowTurn.Input,
			"task_summary": summary.Data,
			"team_result": map[string]any{
				"reply": body,
				"turn": map[string]any{
					"id":              execution.result.Turn.ID,
					"team_id":         execution.activation.teamID,
					"team_session_id": execution.session.ID,
				},
			},
		}
		if _, err := r.enqueueMessage(ctx, session, flowTurn,
			types.MailboxAddress{TeamID: subscriber}, mailboxKindResult, payload); err != nil {
			logging.Warn("task summary subscription could not enqueue", map[string]any{
				"flow_session_id": session.ID,
				"subscriber":      subscriber,
				"error":           err.Error(),
			})
			continue
		}
		notified = true
	}
	if notified {
		r.wakeIfIdle(ctx, session.ID)
	}
}

func taskParentID(flowSessionID string, dispatchedBy *types.TeamSessionRef) string {
	if dispatchedBy == nil || dispatchedBy.TeamSessionID == "" || dispatchedBy.TeamSessionID == flowSessionID {
		return ""
	}
	return dispatchedBy.TeamSessionID
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == want {
			return true
		}
	}
	return false
}

// hasPendingTaskSummary reports whether the subscriber already has an
// undelivered summary for this task. Coalescing on the pending message keeps a
// burst of turns from queuing one wake per turn before the subscriber runs.
func (r *Runtime) hasPendingTaskSummary(ctx context.Context, sessionID, subscriber, taskID string) bool {
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, msg := range box {
		if msg.Status != types.MailboxPending || msg.Kind != mailboxKindResult || msg.To.TeamID != subscriber {
			continue
		}
		data, ok := msg.Payload["task_summary"].(map[string]any)
		if !ok {
			continue
		}
		if id, _ := data["task_id"].(string); id == taskID {
			return true
		}
	}
	return false
}
