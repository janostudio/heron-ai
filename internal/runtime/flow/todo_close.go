package flow

import (
	"context"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// todoCloseTextRunes caps the "未过：" note appended to a todo carried over from
// a failed acceptance record, so the item keeps fitting the next_steps limit.
const todoCloseTextRunes = 300

// todoCloseReasonRunes bounds the reason copied from a record into a todo item.
const todoCloseReasonRunes = 80

// SetStateStore wires the agent state store used to close the caller's todo
// items when a Team result reports which ones it covered. Optional: without it
// the flow leaves caller State untouched.
func (r *Runtime) SetStateStore(stores *state.Store) {
	if r == nil {
		return
	}
	r.states = stores
}

// closeCallerTodos closes, or annotates, the caller's open next_steps entries
// named by the records a finished Team call published.
//
// A record says which todo items it settles through its Data map:
// closed_refs / covered_refs hold item refs (B1, or the i-xxxx item id). A
// failed acceptance verdict (a "fail"/"blocked" status, the form a TestDecision
// record reports) must not close the item: it stays open and carries a one-time
// "未过：<reason>" note instead, so the caller sees the work is not done.
//
// Everything is best-effort: a missing store, an unreadable record or an
// unmatched ref is skipped, never an error — the Team result still has to reach
// the caller's conversation.
func (r *Runtime) closeCallerTodos(ctx context.Context, sessionID string, transcript *types.AgentTranscript, signal TeamResultSignal) {
	if r == nil || r.states == nil || transcript == nil || len(signal.Records) == 0 {
		return
	}
	records := r.callerTodoRecords(ctx, sessionID, signal)
	if len(records) == 0 {
		return
	}
	agentID := callerStateAgentID(transcript, signal)
	if agentID == "" {
		return
	}
	instanceKey := state.InstanceKey(sessionID, signal.CallerSessionID, signal.CallerTeam)
	store, err := r.states.ForInstance(sessionID, instanceKey)
	if err != nil {
		return
	}
	open, err := store.List(ctx, agentID, state.FieldNextSteps)
	if err != nil || len(open) == 0 {
		return
	}
	refs := map[string]types.StateItem{}
	for _, item := range open {
		if item.ID != "" {
			refs[strings.ToUpper(item.ID)] = item
		}
		if ref := callerTodoRefOf(item.Text); ref != "" {
			refs[ref] = item
		}
	}
	actor := "todo_closed_by:" + signal.TeamID
	for _, record := range records {
		passed, failed := recordAcceptanceVerdict(record)
		if !passed && !failed {
			continue // no recognisable verdict: leave the item alone
		}
		reason := recordFailureReason(record)
		for _, ref := range recordTodoRefs(record) {
			item, ok := refs[strings.ToUpper(ref)]
			if !ok {
				continue
			}
			text := ""
			status := types.StateStatusCompleted
			if failed {
				status = "" // keep the item open; only add the note
				text = appendTodoFailureNote(item.Text, reason)
				if text == item.Text {
					continue
				}
			}
			if updateErr := store.Update(ctx, agentID, state.FieldNextSteps, item.ID, text, status, actor); updateErr != nil {
				logging.Info("close caller todo failed", map[string]any{
					"flow_session_id": sessionID,
					"agent_id":        agentID,
					"item_id":         item.ID,
					"error":           updateErr.Error(),
				})
				continue
			}
			delete(refs, strings.ToUpper(ref))
		}
	}
}

// callerTodoRecords reads the flow-scope records this Team result names.
func (r *Runtime) callerTodoRecords(ctx context.Context, sessionID string, signal TeamResultSignal) []types.SharedRecord {
	if r == nil || r.evidence == nil {
		return nil
	}
	all, err := r.evidence.List(ctx, sessionID, types.RecordScopeFlow)
	if err != nil || len(all) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(signal.Records))
	for _, name := range signal.Records {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			wanted[trimmed] = struct{}{}
		}
	}
	// Evidence is append-only: one record name may appear once per revision.
	// Apply only the latest revision per name (the last one in the file, which
	// is the newest publish), so an earlier pass verdict can never settle an
	// item that a later revision failed, or vice versa.
	latest := make(map[string]int)
	for index, record := range all {
		if _, ok := wanted[strings.TrimSpace(record.Name)]; ok {
			latest[strings.TrimSpace(record.Name)] = index
		}
	}
	out := make([]types.SharedRecord, 0, len(latest))
	for _, name := range signal.Records {
		trimmed := strings.TrimSpace(name)
		index, ok := latest[trimmed]
		if !ok {
			continue
		}
		record := all[index]
		// Only an active record is a conclusion; a pending or invalidated one
		// must not settle caller state.
		if record.Status != "" && record.Status != types.RecordActive {
			continue
		}
		delete(latest, trimmed)
		out = append(out, record)
	}
	return out
}

// callerStateAgentID resolves the agent whose State holds the caller's todos.
// Only the transcript's AgentID names a State directory: the call id and the
// team id are not agent names, and reading State under them silently misses
// every item.
func callerStateAgentID(transcript *types.AgentTranscript, signal TeamResultSignal) string {
	if transcript == nil {
		return ""
	}
	return strings.TrimSpace(transcript.AgentID)
}

// recordTodoRefs collects the todo refs a record data map carries under
// closed_refs / covered_refs, tolerating both the in-process and the
// JSON-decoded list shapes.
func recordTodoRefs(record types.SharedRecord) []string {
	var out []string
	for _, key := range []string{"closed_refs", "covered_refs"} {
		switch list := record.Data[key].(type) {
		case []string:
			for _, ref := range list {
				if trimmed := strings.TrimSpace(ref); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		case []any:
			for _, raw := range list {
				text, ok := raw.(string)
				if !ok {
					continue
				}
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
	}
	return out
}

// recordAcceptanceVerdict classifies a record's verdict from its status field.
//
// Only an explicit pass verdict closes a todo — the form an acceptance record
// (pass/approved) and a ChangeSet-style completion record (done/completed)
// both use. A known non-pass verdict keeps the item open and adds the
// one-time "未过：" note. A record with no status, an empty one, or an unknown
// value is not a verdict at all: it is skipped without closing or annotating,
// so an unrecognised status never settles work.
func recordAcceptanceVerdict(record types.SharedRecord) (passed bool, failed bool) {
	status, _ := record.Data["status"].(string)
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pass", "passed", "ok", "approved", "done", "completed":
		return true, false
	case "fail", "failed", "blocked", "refuted", "weakened", "skipped", "no_code_changes":
		return false, true
	default:
		return false, false
	}
}

// recordFailureReason reads the short reason copied into the todo note.
func recordFailureReason(record types.SharedRecord) string {
	if reason, ok := record.Data["reason"].(string); ok && strings.TrimSpace(reason) != "" {
		return truncateRunes(strings.TrimSpace(reason), todoCloseReasonRunes)
	}
	if summary := strings.TrimSpace(record.Summary); summary != "" {
		return truncateRunes(summary, todoCloseReasonRunes)
	}
	return "验收未通过"
}

// appendTodoFailureNote appends the "未过：<reason>" note to an item text once.
// A text that already carries the note is returned unchanged, so a replayed
// result never stacks notes on one item.
func appendTodoFailureNote(text, reason string) string {
	if strings.Contains(text, "未过：") {
		return text
	}
	note := "（未过：" + reason + "）"
	base := []rune(strings.TrimSpace(text))
	limit := todoCloseTextRunes - len([]rune(note))
	if limit < 0 {
		limit = 0
	}
	if len(base) > limit {
		base = base[:limit]
	}
	return string(base) + note
}

// callerTodoRefOf mirrors the Agent side's todo reference extraction: an item
// text starting with "B<digits>" may be addressed by that ref in place of its
// item id.
func callerTodoRefOf(text string) string {
	s := strings.TrimSpace(text)
	s = strings.TrimLeft(s, "[（(【 ")
	if len(s) < 2 || (s[0] != 'B' && s[0] != 'b') {
		return ""
	}
	end := 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 1 {
		return ""
	}
	return strings.ToUpper(s[:end])
}
