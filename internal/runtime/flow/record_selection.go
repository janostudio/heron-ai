package flow

import (
	"context"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// selectFlowRecords keeps the session-wide contract: only records outside any
// task context are considered.
func selectFlowRecords(records []types.SharedRecord, spec types.InputSpec, since time.Time) []types.SharedRecord {
	return selectFlowRecordsInContext(records, spec, since, "", "", "")
}

// selectFlowRecordsInContext selects the records a call input names out of the
// session history.
func selectFlowRecordsInContext(records []types.SharedRecord, spec types.InputSpec, since time.Time, taskContextID, consumerTeam, flowTurnID string) []types.SharedRecord {
	return selectFlowRecordsInContextWithTask(records, spec, since, taskContextID, consumerTeam, flowTurnID, nil)
}

type sameTaskSessionsKey struct{}

// withSameTaskSessions carries the team sessions of the same business task
// (same task_key) into a dispatched Team's record selection. A blocked task
// continued by a new user message needs the upstream records produced before
// that message; those records belong to the same task chain.
func withSameTaskSessions(ctx context.Context, ids map[string]struct{}) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sameTaskSessionsKey{}, ids)
}

func sameTaskSessionsFromContext(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		return nil
	}
	ids, _ := ctx.Value(sameTaskSessionsKey{}).(map[string]struct{})
	return ids
}

// sameTaskRecord reports a flow-scope record produced by an instance of the
// same business task (same task_key).
func sameTaskRecord(record types.SharedRecord, sameTaskSessions map[string]struct{}) bool {
	if record.Scope != types.RecordScopeFlow || len(sameTaskSessions) == 0 {
		return false
	}
	_, ok := sameTaskSessions[record.Producer.TeamSessionID]
	return ok
}

func selectFlowRecordsInContextWithTask(records []types.SharedRecord, spec types.InputSpec, since time.Time, taskContextID, consumerTeam, flowTurnID string, sameTaskSessions map[string]struct{}) []types.SharedRecord {
	if spec.FlowRecords == nil && spec.Records == nil {
		return nil
	}

	allowed := make(map[string]struct{})
	for _, name := range spec.FlowRecords {
		allowed[name] = struct{}{}
	}
	for _, binding := range spec.Records {
		if binding.Record != "" {
			allowed[binding.Record] = struct{}{}
		}
	}

	// Evidence is append-only, so one record id appears once per revision.
	// Without folding to the latest revision, a record that has since been
	// settled reads as active again the moment its earlier copy is scanned.
	latest := make(map[string]int, len(records))
	for index, record := range records {
		latest[record.RecordID] = index
	}

	selected := make([]types.SharedRecord, 0, len(records))
	for index, record := range records {
		if latest[record.RecordID] != index {
			continue
		}
		if _, ok := allowed[record.Name]; !ok {
			continue
		}
		// Only an active record is input. A pending one is a progress line whose
		// work has not come back yet; superseded or invalidated text has already
		// been replaced or contradicted by what happened after it.
		if record.Status != "" && record.Status != types.RecordActive {
			continue
		}
		// A Team does not read its own words from an earlier turn as input. It
		// wrote them, and feeding a progress line back is how the entry Team
		// answered the user with its own sentence from five minutes earlier
		// (fs_xxx). Within one turn the record stays readable: that
		// is a Team continuing its own work, and examples/novel-rp relies on a
		// Team reading the record it produced (lobby declares ScenePlan as both
		// output and input).
		if consumerTeam != "" && record.Producer.TeamID == consumerTeam &&
			!sameTaskRecord(record, sameTaskSessions) &&
			flowTurnID != "" && record.Producer.FlowTurnID != flowTurnID {
			continue
		}
		// 记录跨轮留存：上一轮问题产生的结论不能被当成本轮已确认的事实。
		// 只取本轮会话窗口内的记录，避免 owner 把旧结论直接当答案（s13）。
		// 同一业务任务（同 task_key）的实例产出的 flow 记录例外：任务被
		// 阻塞后由新一轮用户消息续跑时，上游 Team 的产物早于本轮窗口，仍是
		// 本任务链的输入。
		if !sameTaskRecord(record, sameTaskSessions) &&
			!since.IsZero() && !record.CreatedAt.IsZero() && record.CreatedAt.Before(since) {
			continue
		}
		// Tasks are isolated by context: a record produced inside one task
		// context is invisible outside it. Records with no context belong to the
		// session-wide layer (coordination output) and stay visible to everyone,
		// which is what keeps a shared coordinator readable to its tasks.
		//
		// A flow-scope record is the exception: promoting an output to the flow
		// layer is how a team hands its result to the next one (a fix result to
		// the verification team), so it must not also be walled off by the
		// context of the task that produced it.
		if record.Scope != types.RecordScopeFlow &&
			record.Producer.TaskContextID != "" && record.Producer.TaskContextID != taskContextID {
			continue
		}
		selected = append(selected, record)
	}
	return selected
}

func selectFlowRecordsForBinding(records []types.SharedRecord, binding types.FlowTeamBinding, since time.Time, taskContextID, flowTurnID string, sameTaskSessions map[string]struct{}) []types.SharedRecord {
	return selectFlowRecordsInContextWithTask(records, binding.Inputs, since, taskContextID, binding.ID, flowTurnID, sameTaskSessions)
}

func recordIDs(records []types.SharedRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if record.RecordID != "" {
			ids = append(ids, record.RecordID)
		}
	}
	return ids
}
