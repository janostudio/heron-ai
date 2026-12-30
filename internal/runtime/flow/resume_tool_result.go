package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// SetTranscriptStore wires the per-Agent conversation store. Optional: without
// it a finished Team call cannot reach the conversation that made it, and the
// caller has to poll its task instead.
func (r *Runtime) SetTranscriptStore(store types.AgentTranscriptStore) {
	if r == nil {
		return
	}
	r.transcripts = store
}

// TeamResultSignal is what a finished Team call hands back to the conversation
// that made it.
type TeamResultSignal struct {
	TaskID     string
	TeamID     string
	CallerTeam string
	CallID     string
	// CallerSessionID is the TeamSession the call came from. An isolated caller
	// runs on its own instance ("<fs>:<team>:<seq>"), so its transcript key and
	// the activation that runs its wake-up turn both need that instance rather
	// than the team id alone.
	CallerSessionID string
	Status          string
	Reply           string
	Records         []string
	Error           string
	// Failed says the call did not do its work. The answer text alone cannot
	// carry this: a failure that reads like a sentence ("worker could not
	// complete the task: ...") is indistinguishable from a result, and a turn
	// that summarises it sounds like success.
	Failed bool
	// Quiet says the callee's route ended its round without addressing anybody
	// (an on_proceed entry with no target). The answer is still appended to the
	// caller's conversation, but it is an intermediate round, not a conclusion
	// worth a wake-up turn.
	Quiet bool
}

// ResumeForToolResult appends a finished Team call's answer to the caller's
// conversation and runs the loop again.
//
// The answer enters as a tool result, not as a user message: a call coming back
// is exactly what `tool` means, so the model continues from it instead of
// re-reading the original question and answering it a second time. The pair
// (Collect call, tool result) is written by the harness because the model
// cannot know when the callee finishes; both messages are marked injected.
//
// Nothing happens when the session is busy or finished: the answer stays on the
// task record and the next turn reads it, rather than interrupting a running
// loop.
func (r *Runtime) ResumeForToolResult(ctx context.Context, sessionID string, signal TeamResultSignal) error {
	if r == nil || r.transcripts == nil || sessionID == "" {
		return nil
	}
	defer r.resumeLock(sessionID)()

	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return err
	}

	transcriptID := callerTranscriptIDFor(sessionID, signal.CallerSessionID, signal.CallerTeam, signal.CallID)
	transcript, loadErr := r.transcripts.Load(ctx, transcriptID)
	if loadErr != nil || transcript == nil {
		// The caller's own turn may still be running: its transcript is written
		// when that turn ends, while the completion callback fires only once.
		// Wait for the session to settle and read again instead of dropping the
		// answer that arrived a few milliseconds early.
		if waitErr := r.waitForIdle(ctx, sessionID); waitErr != nil {
			logging.Info("resume for tool result deferred", map[string]any{
				"flow_session_id": sessionID,
				"transcript_id":   transcriptID,
				"error":           waitErr.Error(),
			})
			return nil
		}
		transcript, loadErr = r.transcripts.Load(ctx, transcriptID)
	}
	if loadErr != nil || transcript == nil {
		logging.Info("resume for tool result skipped: no transcript", map[string]any{
			"flow_session_id": sessionID,
			"transcript_id":   transcriptID,
		})
		return nil
	}

	// A completion callback can fire more than once for the same task: the
	// process re-scans terminal tasks on startup so a result finished just
	// before a restart is not lost. Delivering it again would append a second
	// Collect pair and run the turn twice, so the transcript is the queue's
	// ledger — one entry per task id.
	if transcriptHasToolResult(transcript, signal.TaskID) {
		return nil
	}

	// Write the answer first, whatever the session is doing. A busy session
	// cannot run the turn now, but dropping the answer would lose it for good:
	// the completion callback fires once. Persisting it means the next turn —
	// the current one finishing, or the user's next message — reads it from the
	// conversation instead of waiting for an event that already happened.
	toolCallID := newID("call")
	// The original task travels back with the result. A Team woken by its own
	// call returning has to know what it was doing: without this it rebuilt the
	// goal from its own State notes (fs_sample_session, 3m30s of rummaging
	// before it dispatched again), and a Team that keeps no notes would have had
	// to guess. The task record is also where the record window starts, so both
	// facts come from one load.
	originalTask := ""
	taskCallID := ""
	scopeSince := time.Now().UTC()
	var taskRecord *types.ToolTask
	if r.tasks != nil {
		if task, taskErr := r.tasks.Load(ctx, signal.TaskID); taskErr == nil && task != nil {
			taskRecord = task
			if !task.CreatedAt.IsZero() {
				scopeSince = task.CreatedAt
			}
			originalTask = strings.TrimSpace(fmt.Sprint(task.Arguments["item"]))
			taskCallID, _ = task.Arguments["call_id"].(string)
		}
	}
	if taskRecord != nil {
		r.publishInterruptedFailureSummary(ctx, session, taskRecord)
	}
	// The result names the todo items it settles (closed_refs / covered_refs on
	// the records it published). Close them in the caller's own State instance
	// before the wake-up turn renders its todo block, so the next turn reads the
	// list the callee just updated instead of the stale one it dispatched from.
	r.closeCallerTodos(ctx, sessionID, transcript, signal)
	if taskCallID == "" {
		taskCallID = signal.CallID
	}
	// The tool result is the Team's answer as text, matching what the Team tool
	// itself returns. A status envelope here reads as "task updated" and invites
	// the model to keep dispatching for the real answer.
	content := strings.TrimSpace(signal.Reply)
	switch {
	case signal.Error != "":
		content = signal.Error
	case content == "":
		content = "The team finished without a written answer."
	}
	if len(signal.Records) > 0 {
		content += fmt.Sprintf("\n\n(records: %s)", strings.Join(signal.Records, ", "))
	}
	if originalTask != "" {
		content += "\n\n(original task: " + truncateRunes(originalTask, 800) + ")"
	}
	transcript.Messages = append(transcript.Messages,
		types.Message{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:        toolCallID,
				Name:      "Collect",
				Arguments: map[string]any{"handles": []any{signal.TaskID}},
			}},
		},
		types.Message{
			Role:       "tool",
			ToolCallID: toolCallID,
			Content:    content,
		},
	)
	transcript.UpdatedAt = time.Now().UTC()
	if saveErr := r.transcripts.Save(ctx, *transcript); saveErr != nil {
		return saveErr
	}

	// A quiet result is an intermediate round (the callee's route named no
	// target): it stays in the caller's conversation for the next turn that
	// does happen, but it does not start one of its own. A failure is never
	// quiet — the caller has to see what failed.
	if signal.Quiet && !signal.Failed && signal.Error == "" {
		logging.Info("resume for tool result skipped: quiet route", map[string]any{
			"flow_session_id": sessionID,
			"team_id":         signal.TeamID,
			"task_id":         signal.TaskID,
		})
		return nil
	}

	// Wait for the session to become idle. A Team's answer often lands while the
	// caller's own wake-up turn is still running; giving up there is what made
	// the result disappear intermittently.
	if waitErr := r.waitForIdle(ctx, sessionID); waitErr != nil {
		logging.Info("resume for tool result deferred", map[string]any{
			"flow_session_id": sessionID,
			"error":           waitErr.Error(),
		})
		return nil
	}
	session, err = r.loadSession(ctx, sessionID)
	if err != nil {
		return err
	}

	activator := signal.CallerTeam
	if activator == "" {
		activator = transcript.TeamID
	}
	// The resumed turn answers the question that dispatched this call, so its
	// record window starts when the call was dispatched — not when the callee
	// finished. Anchoring at "now" excluded the very record that triggered the
	// resume (published a moment earlier), which left the caller's declared
	// flow_records empty and produced no session.record.consumed edge for the
	// display layer to draw (A→B fixture, 2026-10-28). scopeSince was read above.
	// A failed dispatch is not a result to summarise: it is a request that did
	// not happen. Carry it into the turn so the turn ends failed with the reason
	// instead of producing a confident-sounding narration of work nobody did.
	var failure error
	switch {
	case strings.TrimSpace(signal.Error) != "":
		failure = fmt.Errorf("dispatched team %q failed: %s", signal.TeamID, strings.TrimSpace(signal.Error))
	case signal.Status == string(types.ToolTaskCancelled):
		// A cancelled call did not produce an answer either. Treating it as a
		// success makes the turn summarise work nobody did and retires the
		// caller's progress as if it had been replaced by a conclusion.
		failure = fmt.Errorf("dispatched team %q was cancelled before it answered", signal.TeamID)
	case signal.Status == string(types.ToolTaskFailed):
		failure = fmt.Errorf("dispatched team %q failed without a reason", signal.TeamID)
	case signal.Failed:
		reason := strings.TrimSpace(signal.Reply)
		if reason == "" {
			reason = "no reason reported"
		}
		failure = fmt.Errorf("dispatched team %q could not complete the task: %s", signal.TeamID, reason)
	}
	// The call is back, so the caller's "still working on it" is no longer the
	// state of the world. Retire it before the next turn reads records: leaving
	// it active is how a progress line outlived the work it described. The
	// retirement is scoped to the call that returned — a sibling call still in
	// flight keeps its own progress line.
	if settleErr := r.settleCallerProgress(ctx, session.ID, activator, taskCallID, failure != nil); settleErr != nil {
		logging.Info("settle caller progress failed", map[string]any{
			"flow_session_id": session.ID,
			"team_id":         activator,
			"call_id":         taskCallID,
			"error":           settleErr.Error(),
		})
	}
	// The callee's conclusion can reach the caller twice: once by the route
	// wake (proceed / on_proceed) that runs the caller's turn with the record,
	// and once here as the Team tool result. When the route turn already
	// consumed the record and answered, running this turn again publishes a
	// second identical reply to the user.
	if failure == nil && r.conclusionAlreadyDelivered(ctx, session.ID, signal.TeamID, activator) {
		logging.Info("resume for tool result skipped: conclusion already delivered", map[string]any{
			"flow_session_id": session.ID,
			"team_id":         activator,
			"callee":          signal.TeamID,
			"task_id":         signal.TaskID,
		})
		return nil
	}
	_, runErr := r.runTurnWithOrigin(ctx, r.definitions.Snapshot(), session, "", resultRelayBlocks(),
		[]activation{r.toolResultActivation(ctx, session.ID, signal, activator)}, turnOriginTool, scopeSince, nil, failure)
	if runErr != nil {
		return fmt.Errorf("run turn for tool result: %w", runErr)
	}
	// The result has been delivered and summarised, so it leaves the caller's
	// task ledger. Written after the turn, not before: a turn that failed has
	// summarised nothing, and the task has to stay listed for another attempt.
	if ackErr := r.acknowledgeTask(ctx, signal.TaskID); ackErr != nil {
		logging.Info("acknowledge task failed", map[string]any{
			"flow_session_id": sessionID,
			"task_id":         signal.TaskID,
			"error":           ackErr.Error(),
		})
	}
	return nil
}

// transcriptHasToolResult reports whether this Task already has its Collect
// pair delivered into the conversation. A model-issued Collect call that only
// returned a pending status is not a delivery: the runtime still has to
// append the real result when the task finishes.
func transcriptHasToolResult(transcript *types.AgentTranscript, taskID string) bool {
	if transcript == nil || taskID == "" {
		return false
	}
	for index, message := range transcript.Messages {
		for _, call := range message.ToolCalls {
			if call.Name != "Collect" {
				continue
			}
			handles, _ := call.Arguments["handles"].([]any)
			matched := false
			for _, handle := range handles {
				if handle == taskID {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if collectCallIsPendingResult(transcript.Messages[index+1:], call.ID) {
				continue
			}
			return true
		}
	}
	return false
}

// collectCallIsPendingResult reports whether the tool message paired with the
// Collect call is a pending status response rather than a delivered result.
func collectCallIsPendingResult(messages []types.Message, callID string) bool {
	for _, message := range messages {
		if message.Role != "tool" || message.ToolCallID != callID {
			continue
		}
		return strings.Contains(message.Content, `"pending":true`)
	}
	return false
}

// callerTranscriptID mirrors the Agent side's transcript naming: one
// conversation per Agent per Flow session.
func callerTranscriptID(flowSessionID, teamID, callID string) string {
	team := teamID
	if team == "" {
		team = "flow"
	}
	call := callID
	if call == "" {
		call = "agent"
	}
	return fmt.Sprintf("%s:%s:%s", flowSessionID, team, call)
}

// callerTranscriptIDFor keys the caller's conversation by its TeamSession when
// that is known: an isolated instance's transcript is "<teamSessionID>:<call>",
// which the team-only key never matches.
func callerTranscriptIDFor(flowSessionID, callerSessionID, teamID, callID string) string {
	if callerSessionID == "" {
		return callerTranscriptID(flowSessionID, teamID, callID)
	}
	call := callID
	if call == "" {
		call = "agent"
	}
	return fmt.Sprintf("%s:%s", callerSessionID, call)
}

// toolResultActivation builds the activation that runs the caller's wake-up
// turn. A shared caller needs only its team id; an isolated caller runs on its
// own instance, so the activation carries that instance's identity (the Flow
// refuses to run an isolated Team on the shared slot).
func (r *Runtime) toolResultActivation(ctx context.Context, flowSessionID string, signal TeamResultSignal, activator string) activation {
	wake := activation{teamID: activator}
	if signal.CallerSessionID == "" {
		return wake
	}
	instances, err := r.loadTeamInstances(ctx, flowSessionID)
	if err != nil {
		return wake
	}
	for _, list := range instances {
		for _, instance := range list {
			if instance.ID != signal.CallerSessionID {
				continue
			}
			wake.sessionSeq = instance.SessionSeq
			wake.taskKey = instance.TaskKey
			wake.taskContextID = instance.TaskContextID
			wake.taskDepth = instance.TaskDepth
			wake.dispatchedBy = instance.DispatchedBy
			wake.authorization = instance.Authorization
			wake.subscriptions = instance.Subscriptions
			wake.dispatchCount = instance.DispatchCount
			wake.reopenCount = instance.ReopenCount
			return wake
		}
	}
	return wake
}

// settleCallerProgress retires the caller's progress records now that the call
// behind them has come back.
//
// A pending record says "handed it on, waiting for the answer". Once the answer
// exists that sentence is no longer the state of the world: it is either
// replaced by the caller's next conclusion (superseded) or contradicted by a
// failure (invalidated). Leaving it active is what let a two-minute-old "正在
// 取证" be relayed as the current progress after the callee had already died
// (fs_sample_session).
//
// Scoped by call id: a Team may hold several calls at once, and one coming back
// says nothing about the others' progress lines. An empty call id falls back to
// the team, which is the old behaviour for records written without one.
func (r *Runtime) settleCallerProgress(ctx context.Context, sessionID, callerTeam, callID string, failed bool) error {
	if r == nil || r.evidence == nil || callerTeam == "" {
		return nil
	}
	records, err := r.evidence.List(ctx, sessionID, types.RecordScopeFlow)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Append-only evidence: one id appears once per revision, and the last copy
	// is the current one.
	latest := make(map[string]types.SharedRecord, len(records))
	for _, record := range records {
		latest[record.RecordID] = record
	}
	status := types.RecordSuperseded
	if failed {
		status = types.RecordInvalidated
	}
	for _, record := range latest {
		if record.Status != types.RecordPending || record.Producer.TeamID != callerTeam {
			continue
		}
		if callID != "" && record.Producer.CallID != callID {
			continue
		}
		record.Status = status
		record.Revision++
		if err := r.evidence.Publish(ctx, sessionID, record); err != nil {
			return err
		}
	}
	return nil
}

// waitForIdle polls until the session can accept a turn again.
//
// waiting_tool is "no turn running, waiting for Tool tasks to report": the
// result arriving is what it was waiting for, so the caller turn can start.
// Treating it as busy left every Team result deferred until the timeout and
// then dropped, because a completion callback fires only once.
//
// There is no deadline: a session that is still running another turn is busy,
// not stuck, and a turn can legitimately run for minutes. Giving up early is
// what loses the wake-up — the callback fires once and nothing resumes the
// result later. A terminal session fails at once (it will never go idle), and
// ctx cancellation is the only other way out.
func (r *Runtime) waitForIdle(ctx context.Context, sessionID string) error {
	for {
		session, err := r.loadSession(ctx, sessionID)
		if err != nil {
			return err
		}
		switch session.Status {
		case types.SessionIdle, types.SessionCreated, types.SessionWaitingTool:
			return nil
		case types.SessionCompleted, types.SessionFailed, types.SessionCancelled,
			types.SessionInterrupted, types.SessionClosed:
			// A terminal session will never become idle again: waiting would
			// park this callback until ctx is cancelled.
			return fmt.Errorf("session is %s; a tool result cannot resume it", session.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// conclusionAlreadyDelivered reports whether the callee's latest conclusion
// record was already handed to the caller by a route wake. The route wake and
// the Team tool result carry the same conclusion, so the tool-result wake
// skips a turn the route already answered.
func (r *Runtime) conclusionAlreadyDelivered(ctx context.Context, sessionID, callee, caller string) bool {
	if strings.TrimSpace(callee) == "" || strings.TrimSpace(caller) == "" {
		return false
	}
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return false
	}
	latestID := ""
	for _, event := range events {
		if event.Type != types.EventSharedRecordPublished {
			continue
		}
		record, ok := sharedRecordFromPayload(event.Payload)
		if !ok || strings.TrimSpace(record.RecordID) == "" {
			continue
		}
		if record.Producer.TeamID != callee || record.Scope != types.RecordScopeFlow {
			continue
		}
		if record.Kind == "task_summary" || record.Kind == "task_brief" {
			continue
		}
		latestID = record.RecordID
	}
	if latestID == "" {
		return false
	}
	for _, event := range events {
		if event.Type != types.EventSharedRecordDelivered {
			continue
		}
		team, _ := event.Payload["team"].(string)
		if team == "" {
			team = event.TeamID
		}
		if team != caller {
			continue
		}
		for _, id := range payloadStrings(event.Payload, "record_ids") {
			if id == latestID {
				return true
			}
		}
	}
	return false
}

// sharedRecordFromPayload decodes the record a record event carries, both as
// the typed struct (in-memory) and as a generic map (after a JSONL replay).
func sharedRecordFromPayload(payload map[string]any) (types.SharedRecord, bool) {
	if payload == nil {
		return types.SharedRecord{}, false
	}
	raw, ok := payload["record"]
	if !ok {
		return types.SharedRecord{}, false
	}
	switch value := raw.(type) {
	case types.SharedRecord:
		return value, true
	case *types.SharedRecord:
		if value == nil {
			return types.SharedRecord{}, false
		}
		return *value, true
	case map[string]any:
		data, err := json.Marshal(value)
		if err != nil {
			return types.SharedRecord{}, false
		}
		var record types.SharedRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return types.SharedRecord{}, false
		}
		return record, true
	default:
		return types.SharedRecord{}, false
	}
}

// publishInterruptedFailureSummary publishes the TaskSummary a restart
// interruption never got to publish (the team turn was killed mid-round, so
// RunTeam never ran its finalize step). The failure still belongs in the
// milestone stream and to subscribed observers.
func (r *Runtime) publishInterruptedFailureSummary(ctx context.Context, session types.FlowSession, task *types.ToolTask) {
	if r == nil || task == nil {
		return
	}
	if task.Status != types.ToolTaskFailed || task.Error != agent.InterruptedByRestartError {
		return
	}
	defs := r.definitions.Snapshot()
	if defs == nil || !defs.Flow.AllowUserTaskContinue {
		return
	}
	teamID, _ := task.Arguments["team_id"].(string)
	taskKey, _ := task.Arguments["task_key"].(string)
	callerTeam, _ := task.Arguments["caller_team"].(string)
	teamID = strings.TrimSpace(teamID)
	taskKey = strings.TrimSpace(taskKey)
	if teamID == "" || taskKey == "" {
		return
	}
	binding, ok := defs.Flow.Teams[teamID]
	if !ok || !binding.EffectiveLifecycle().IsIsolated() {
		return
	}
	teamSession := r.latestTaskSession(ctx, session.ID, teamID, taskKey)
	if teamSession == nil {
		teamSession = &types.TeamSession{
			FlowSessionID: session.ID,
			TeamID:        teamID,
			TaskKey:       taskKey,
			Lifecycle:     types.TeamLifecycleIsolated,
		}
	}
	finished := time.Now().UTC()
	if task.FinishedAt != nil {
		finished = *task.FinishedAt
	}
	flowTurn := types.FlowTurn{ID: "ft-recovered-" + task.ID, FlowSessionID: session.ID}
	execution := teamExecution{
		activation: activation{teamID: teamID, callerTeam: callerTeam},
		session:    *teamSession,
		result: types.TeamTurnResult{
			Turn: types.TeamTurn{
				ID:         "recovered-" + task.ID,
				TeamID:     teamID,
				StartedAt:  task.CreatedAt,
				FinishedAt: &finished,
			},
			Error: task.Error,
		},
	}
	summary := r.taskSummaryRecord(flowTurn, execution)
	if summary == nil {
		return
	}
	if events, err := r.replayFlowEvents(ctx, session.ID); err == nil {
		for _, event := range events {
			if event.Type != types.EventSharedRecordPublished {
				continue
			}
			if record, ok := sharedRecordFromPayload(event.Payload); ok && record.RecordID == summary.RecordID {
				return
			}
		}
	}
	if err := r.publishFlowRecord(ctx, session, flowTurn, *summary); err != nil {
		logging.Warn("publish interrupted task summary", map[string]any{
			"flow_session_id": session.ID,
			"team_id":         teamID,
			"error":           err.Error(),
		})
		return
	}
	r.notifyTaskSubscribers(ctx, session, flowTurn, execution, *summary)
}

// latestTaskSession finds the newest TeamSession of an isolated instance for
// the summary of a recovered task, whose turn never got to publish one.
func (r *Runtime) latestTaskSession(ctx context.Context, sessionID, teamID, taskKey string) *types.TeamSession {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return nil
	}
	var latest *types.TeamSession
	for _, event := range events {
		if event.Type != types.EventTeamSessionCreated && event.Type != types.EventTeamSessionUpdated {
			continue
		}
		session, ok := decodeTeamSession(event.Payload)
		if !ok {
			continue
		}
		if session.TeamID == teamID && strings.TrimSpace(session.TaskKey) == taskKey {
			copied := session
			latest = &copied
		}
	}
	return latest
}
