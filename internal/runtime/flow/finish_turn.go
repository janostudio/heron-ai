package flow

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func withDeliveries(result types.FlowTurnResult, deliveries []types.UserDelivery) types.FlowTurnResult {
	if len(deliveries) > 0 {
		result.Deliveries = deliveries
	}
	return result
}

// deliveryPayload renders deliveries as plain maps so the event survives a JSONL
// round-trip without changing shape for the caller.
func deliveryPayload(deliveries []types.UserDelivery) []map[string]any {
	if len(deliveries) == 0 {
		return nil
	}
	items := make([]map[string]any, 0, len(deliveries))
	for _, delivery := range deliveries {
		item := map[string]any{"text": delivery.Text}
		if delivery.TeamID != "" {
			item["team_id"] = delivery.TeamID
		}
		if delivery.MessageID != "" {
			item["message_id"] = delivery.MessageID
		}
		items = append(items, item)
	}
	return items
}

func (r *Runtime) finishTurn(
	ctx context.Context,
	result types.FlowTurnResult,
	status types.SessionStatus,
	runErr error,
) (types.FlowTurnResult, error) {
	// A cancelled turn reaches here through the very context Cancel cancelled.
	// The terminal event is the only record that the turn stopped, so it has to
	// be written on a context that is still alive.
	ctx = writeEvenIfCancelled(ctx)
	if logging.IsCancellation(runErr) {
		// Cancellation is not a failure of the work: it is the outcome the user
		// asked for, and reporting it as "failed" sends them looking for a bug.
		// The check is text-aware on purpose: a Team reports its reason as a
		// string, and a string cannot be unwrapped, so errors.Is alone let a
		// cancelled turn finish as failed.
		status = types.SessionCancelled
		runErr = errors.New("turn cancelled")
	}
	now := time.Now().UTC()
	currentStatus := r.sessionStatusOf(ctx, result.Session.ID)
	result.Session.Status = sessionStatusAfterTurn(status)
	// Another turn of this session may still be running: the session stays
	// running until the last one ends, or a client would read it as idle while
	// work is in flight. A waiting status is kept as-is: it names an action the
	// session still owes (an approval) and running would hide it.
	if result.Session.Status == types.SessionIdle && r.liveTurnCount(result.Session.ID) > 1 {
		result.Session.Status = types.SessionRunning
	}
	// Another turn may have parked on an approval while this one was finishing;
	// its state is not ours to clear.
	if result.Session.Status == types.SessionIdle && currentStatus == types.SessionWaitingApproval {
		result.Session.Status = types.SessionWaitingApproval
	}
	// A Team parked on a Tool task keeps the session in waiting_tool: the
	// completion callback only resumes a session in that state, so a parallel
	// turn ending must not clear it while the task is still out. Only an
	// existing waiting_tool is preserved: an ordinary turn that dispatched an
	// async Team (Team tool) must still end idle, or its result wake-up would
	// wait for an idle state the session never reaches.
	if result.Session.Status == types.SessionIdle &&
		currentStatus == types.SessionWaitingTool &&
		r.hasPendingToolTask(ctx, result.Session.ID) {
		result.Session.Status = types.SessionWaitingTool
	}
	result.Session.UpdatedAt = now
	/* The Team says who the turn is actually waiting for — AskUserQuestion sets
	 * user, a running Tool sets tool. turnEndpoint can only derive it from the
	 * session status, and every idle turn looks like "waiting for user" there,
	 * so its answer must not overwrite the specific one. */
	teamAwaiting := result.Turn.Awaiting
	stopReason, awaiting := turnEndpoint(status, runErr)
	result.Turn.StopReason = stopReason
	result.Turn.Awaiting = awaiting
	result.Turn.FinishedAt = &now
	if runErr != nil {
		result.Error = runErr.Error()
	}
	if status == types.SessionFailed {
		logging.ErrorUnlessCancelled(errors.New(result.Error), "flow turn failed", map[string]any{
			"flow_session_id": result.Session.ID,
			"flow_turn_id":    result.Turn.ID,
		})
	}

	// A caller relaying this turn needs the answer, not every intermediate
	// hop concatenated: FinalReply is the hop that ended the turn. Fall back
	// to the concatenation for turns that never reached that hop (a failure
	// before any route resolved).
	replyForCaller := result.Reply
	if strings.TrimSpace(result.FinalReply) != "" {
		replyForCaller = result.FinalReply
	}
	// Intermediate was decided when the turn started, from the activator of
	// its first hop. A mailbox turn may start with an activator and still end
	// at the entry Team — that final hop answers the user, so the turn is not
	// an intermediate step after all.
	if result.FinalReplyFromEntry {
		result.Turn.Intermediate = false
	}
	// A turn that ends while a Team it dispatched is still running is a progress
	// report, not an answer: the result coming back is where the user-visible
	// conclusion appears. Saying so keeps a client from presenting "已转给执行侧…"
	// as if it were the outcome — the shape that made multi-hop work look like
	// three repeated non-answers.
	if status == types.SessionIdle && r.hasPendingTeamCallFor(ctx, result.Session.ID, result.TeamResults) {
		result.Turn.Intermediate = true
	}
	// An intermediate turn has no answer, so it must not carry one in *any* shape.
	// Clearing only the event payload left the JSON-RPC response still holding
	// the progress line — that is the copy s20's client rendered as a message.
	if result.Turn.Intermediate {
		result.Reply = ""
		result.FinalReply = ""
		// Each Team's reply is a copy of the same progress line. Keeping them
		// "for diagnostics" is what let the text escape three times; the turn and
		// team records still carry it for anyone debugging from the event stream.
		for index := range result.TeamResults {
			result.TeamResults[index].Reply = ""
		}
		// A wake-up exists to tell the user what changed, so its text is a
		// delivery even when the turn is intermediate. Without this the one
		// message the feature is for is cleared by the rule above: the turn is
		// intermediate precisely because the downstream Team it is checking on
		// is still running.
		if result.Turn.Origin == turnOriginWakeup && strings.TrimSpace(replyForCaller) != "" {
			result.Deliveries = append(result.Deliveries, types.UserDelivery{
				MessageID: result.Turn.ID,
				TeamID:    result.FinalReplyTeam,
				Text:      truncateDelivery(replyForCaller, maxDeliveryChars),
			})
		}
	}
	// The turn's input snapshot is written once, with the started event. It is
	// the largest field a turn carries (the injected context blocks), and the
	// ended event is read for its terminal state, so repeating it here doubles
	// the size of the stream for a payload no reader combines with anything but
	// the start record.
	endedTurn := result.Turn
	endedTurn.ContextBlocks = nil
	payload := map[string]any{
		"session": result.Session,
		"turn":    endedTurn,
		"error":   result.Error,
		// reply and origin are hoisted to the top level because a caller
		// relaying the answer of an unattended turn reads them without
		// decoding the turn record.
		// A turn that stopped to ask has no answer: its reply is the Tool's own
		// confirmation, and publishing that reads as the assistant repeating a
		// system line. The question travels in pending_input instead.
		// Only a turn that stopped to ask drops its reply: there the text is the
		// Tool's own confirmation, and the question travels in pending_input. An
		// ordinary answer also ends "waiting for user", which is why this reads
		// the Team's signal rather than the derived status.
		"reply": replyPayloadField(replyForCaller,
			result.Turn.Intermediate || teamAwaiting == types.AwaitingUser),
		"origin": result.Turn.Origin,
		// origin says how the turn was woken (a mailbox message), not who
		// wrote the text. Consumers attributing a message to its producer
		// must read team.
		"team": result.FinalReplyTeam,
		// Contributors is the turn's provenance: which Team said what, and
		// which Team asked it. A reply written by the coordinating Team is a
		// restatement of other Teams' results; without this a consumer can
		// only see the writer and has to guess the source.
		"contributors": contributorPayload(result.TeamResults, result.Turn.Intermediate),
		"intermediate": result.Turn.Intermediate,
		// Deliveries travel with the turn event: they are results the user
		// must see as their own messages, independent of the reply above.
		"deliveries": deliveryPayload(result.Deliveries),
		// Two top-level fields so a reader never has to map an event name to a
		// status: stop_reason says how it ended, awaiting says who it waits for.
		"stop_reason": string(stopReason),
		"awaiting":    string(awaiting),
	}
	// A tripped backstop carries structured facts alongside its message, so a
	// reader can mark the turn, highlight the looping edges, or count how often
	// a limit fires without parsing the error string back into fields.
	var limit *limitError
	if errors.As(runErr, &limit) {
		payload["limit"] = limit.Payload()
	}
	if err := r.appendSessionEvent(ctx, result.Session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: result.Session.ID,
			FlowTurnID:    result.Turn.ID,
		},
		Payload: payload,
	}); err != nil {
		return result, err
	}
	/* A turn ending is a session state change, and it is recorded as one. Every
	 * other reader — the list, the record, a client asking "is this over" — reads
	 * session.updated; leaving the last of those at "running" is what made a
	 * finished turn look like it was still executing, and the field only got
	 * corrected at the next turn's start. */
	if err := r.appendSessionEvent(ctx, result.Session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventFlowSessionUpdated,
			FlowSessionID: result.Session.ID,
		},
		Payload: map[string]any{"session": result.Session},
	}); err != nil {
		return result, err
	}
	// Pairs with "flow turn started": the two lines let a reader follow any turn
	// from the process log alone, at the level a deployment actually runs.
	logging.Info("flow turn finished", map[string]any{
		"flow_session_id": result.Session.ID,
		"flow_turn_id":    result.Turn.ID,
		"stop_reason":     string(result.Turn.StopReason),
		"awaiting":        string(result.Turn.Awaiting),
		"team":            result.FinalReplyTeam,
		"intermediate":    result.Turn.Intermediate,
		"error":           result.Error,
		"duration_ms":     now.Sub(result.Turn.StartedAt).Milliseconds(),
	})
	// A message that arrived while this turn was running is waiting in the
	// mailbox. Start it now, in its own goroutine: this turn still holds the
	// caller's lock, and running it inline would either recurse or deadlock.
	go r.drainQueuedInput(context.Background(), result.Session.ID)
	return result, runErr
}

// contributorPayload lists what each Team in the turn said, in completion order.
// Replies are capped: this is provenance for display, not a transcript.
//
// CallerTeam is deliberately not included. It is whatever the Team wrote into
// its route as "return the result here", filled by the model and often naming
// the Team it just called — so it reads as both upstream and downstream
// depending on the turn. Exposing it as lineage would state a relationship the
// engine never recorded. The activation edge is engine-owned and belongs in
// TeamTurn if it is ever needed.
func contributorPayload(results []types.TeamTurnResult, intermediate bool) []map[string]any {
	// An intermediate turn has no answer to attribute. Its contributors carry the
	// same progress lines as its reply — s20's payload had reply="" and still
	// shipped "已转给执行侧…" here, which is all a client needs to render it.
	if intermediate {
		return nil
	}
	items := make([]map[string]any, 0, len(results))
	for _, result := range results {
		reply := strings.TrimSpace(result.Reply)
		if reply == "" {
			continue
		}
		items = append(items, map[string]any{
			"team":  result.Turn.TeamID,
			"reply": truncateRunes(reply, 300),
		})
	}
	return items
}

// truncateRunes caps text by rune count, marking the cut.
func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// runningTeams lists Teams of this session that are still executing in this
// process: started, never finished, and present in the runtime's busy set.
// A failed turn may have launched an async Team that keeps running after the
// turn itself failed. Starting a new turn then would stack a second turn on top
// of results still being produced, so continuation waits for them to drain —
// a transient condition, unlike the terminal session status this call no longer
// treats as blocking.
