package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// contextBlocksOf reads the blocks stored with a queued message back into the
// shape a turn expects. The mailbox payload is plain JSON, so the blocks come
// back as generic maps and need one round trip through the encoder; a payload
// written before blocks were stored simply has none.
func contextBlocksOf(payload map[string]any) []types.ContextBlock {
	raw, ok := payload["context_blocks"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var blocks []types.ContextBlock
	if err := json.Unmarshal(data, &blocks); err != nil {
		return nil
	}
	return blocks
}

// mailboxKindUser is a message the user sent while the session was busy.
//
// The mailbox carries two things, not one: results coming back from a Team, and
// input arriving mid-turn. Both are "work for the next turn", and both have the
// same problem — the current turn cannot be interrupted, so they must wait
// somewhere durable. Refusing the message instead is what made a second question
// fail outright while a first one was still running its follow-up turns.
const mailboxKindUser = "user"

// mailboxKindEvent is an external event delivered while the session could not
// take a turn right now. It waits like a user message but runs as an event
// turn, and it is never handed to a Team as dispatched work: the inbox drain
// and the mailbox wake-up only look at work/result messages.
const mailboxKindEvent = "event"

// userInputQueuedReply is what the caller shows the user when their message was
// stored rather than executed.
const userInputQueuedReply = "已收到，当前任务完成后继续处理。"

// userInputSteeredReply is the queued reply minus the wait: the running turn
// takes the message at its next model round instead of finishing first.
const userInputSteeredReply = "已插入当前轮次：下一个决策前会带着这条消息重新规划。"

// queueUserInput stores a message that arrived while the session was running.
//
// Returning it as queued rather than as an error keeps the promise the user
// made by sending it: the message is not rejected, only deferred. The turn that
// is running will start it as soon as it finishes (see drainQueuedInput).
//
// The context blocks travel with the message. They carry the attachments — an
// image the user pasted while the previous answer was still being produced — and
// storing only the text would drop them silently: the queued turn would run
// against a message the user never sent.
func (r *Runtime) queueUserInput(ctx context.Context, session types.FlowSession, in types.UserInput) (types.FlowTurnResult, error) {
	_, result, err := r.enqueueUserInput(ctx, session, in)
	return result, err
}

// enqueueUserInput is queueUserInput with the stored message handed back, so the
// caller can also push it into a running turn's inbox (see steerUserInputFor).
func (r *Runtime) enqueueUserInput(ctx context.Context, session types.FlowSession, in types.UserInput) (types.MailboxMessage, types.FlowTurnResult, error) {
	defs := r.definitions.Snapshot()
	aimed := strings.TrimSpace(in.Team)
	target := aimed
	if target == "" {
		target = defs.Flow.EntryTeamID
	}
	if target == "" {
		return types.MailboxMessage{}, types.FlowTurnResult{}, fmt.Errorf("flow has no entry team; cannot queue input")
	}
	// The stored message keeps the text as typed and carries the target beside
	// it. A later drain has no other way to know where the message was aimed:
	// the prefix is stripped before the Team reads it.
	//
	// Only an explicit target is recorded. The drain falls back to the entry
	// Team when the key is absent, so writing the resolved target here as well
	// would make every queued message read as aimed — and aimed is not just a
	// label: it becomes activation.force, which bypasses the in-turn dependency
	// gate. Ordinary queued work must not be allowed to run past a failed
	// dependency (see takeReadyActivations).
	payload := map[string]any{"input": in.Text}
	if aimed != "" {
		payload["target_team"] = aimed
	}
	if len(in.Blocks) > 0 {
		payload["context_blocks"] = in.Blocks
	}
	// The task identity travels with the message: a queued message that named an
	// isolated instance has to reach that same instance, and the mailbox copy is
	// the only record of which one it named.
	if key := strings.TrimSpace(in.TaskKey); key != "" {
		payload["task_key"] = key
	}
	kind := mailboxKindUser
	if isExternalOrigin(in.Origin) {
		kind = mailboxKindEvent
		payload["origin"] = in.Origin
		if in.Trigger != nil {
			payload["trigger"] = in.Trigger
		}
		if len(in.DispatchParams) > 0 {
			payload["dispatch"] = in.DispatchParams
		}
	}
	msg, err := r.enqueueMessage(ctx, session, types.FlowTurn{},
		types.MailboxAddress{TeamID: target},
		kind,
		payload,
	)
	if err != nil {
		return types.MailboxMessage{}, types.FlowTurnResult{}, err
	}
	logging.Info("user input queued behind a running turn", map[string]any{
		"flow_session_id": session.ID,
		"session_status":  string(session.Status),
	})
	return msg, types.FlowTurnResult{
		Session: session,
		Queued:  true,
		Reply:   userInputQueuedReply,
	}, nil
}

// drainQueuedInput runs stored user messages whose Team is free, each in its
// own turn.
//
// It is called after a turn finishes and after a message is accepted, in its
// own goroutine: the finished turn still holds the caller's lock, and starting
// the next one inline would either recurse or deadlock. The lock is taken here
// so two drains cannot claim the same message.
//
// A message is served as soon as its own Team is free, even while another
// Team's turn is still running: the target Team decides the queue, not the
// session — that is what lets a person activate any Team at any time.
func (r *Runtime) drainQueuedInput(ctx context.Context, sessionID string) {
	defer r.resumeLock(sessionID)()

	for {
		next, session, ok := r.pendingUserInput(ctx, sessionID)
		if !ok {
			// Nothing is queued, or every queued message belongs to a Team
			// that is busy right now. Either way this drain is done: the turn
			// holding that Team calls us again when it ends.
			return
		}
		claimed, err := r.claimMessage(ctx, session, next)
		if err != nil {
			logging.Error("claim queued user input", map[string]any{
				"flow_session_id": sessionID,
				"message_id":      next.MessageID,
				"error":           err.Error(),
			})
			return
		}
		input, _ := claimed.Payload["input"].(string)
		blocks := contextBlocksOf(claimed.Payload)
		defs := r.definitions.Snapshot()
		target, _ := claimed.Payload["target_team"].(string)
		taskKey := payloadString(claimed.Payload, "task_key")
		origin := originFromInput(payloadString(claimed.Payload, "origin"))
		dispatchParams := dispatchParamsOf(claimed.Payload)
		trigger := triggerOf(claimed.Payload)
		// An aimed message carries force for the same reason the immediate path
		// does: the in-turn dependency gate only sees what finished inside this
		// turn, while "@name" is asking to continue from a step that a previous
		// turn prepared. Waiting in the mailbox does not change what it means.
		aimed := strings.TrimSpace(target) != ""
		if !aimed {
			target = defs.Flow.EntryTeamID
		}
		// The message waited in the mailbox precisely because the dependency might
		// still be producing. Now that its turn is due, the answer is known. If it
		// never produced what it promised, running the Team would fail where the
		// person cannot see why: retire the message with the reason on it instead,
		// and let the ones behind it run.
		if err := r.checkTargetDependencies(ctx, session, target); err != nil {
			if _, deadErr := r.markMessageDead(ctx, session, claimed, err.Error()); deadErr != nil {
				logging.Error("retire undeliverable queued input", map[string]any{
					"flow_session_id": sessionID,
					"message_id":      claimed.MessageID,
					"error":           deadErr.Error(),
				})
			}
			continue
		}
		work, activationErr := r.userActivation(ctx, session.ID, target, taskKey, aimed)
		if activationErr != nil {
			// The message cannot run: the instance it names is gone or the
			// session is at its ceiling. Retire it with the reason on it instead
			// of retrying forever and blocking the messages behind it.
			if _, deadErr := r.markMessageDead(ctx, session, claimed, activationErr.Error()); deadErr != nil {
				logging.Error("retire undeliverable queued input", map[string]any{
					"flow_session_id": sessionID,
					"message_id":      claimed.MessageID,
					"error":           deadErr.Error(),
				})
			}
			continue
		}
		// Reserve the slot before handing the turn to its goroutine: the next
		// iteration must see the target as busy, or a second message for it
		// would start a second turn at the same time. An isolated instance
		// reserves its own slot, so a sibling instance is not held back by it.
		work.dispatchParams = dispatchParams
		work.trigger = trigger
		isolated := work.sessionSeq > 0
		if isolated {
			r.reserveInstanceTurn(sessionID, target, work.taskKey)
		} else {
			r.reserveTeamTurn(sessionID, target)
		}
		go func(defs *types.Definitions, session types.FlowSession, target string, work activation, isolated bool, input string, blocks []types.ContextBlock, origin string, claimed types.MailboxMessage) {
			released := false
			release := func() {
				if released {
					return
				}
				released = true
				if isolated {
					r.releaseInstanceTurn(sessionID, target, work.taskKey)
				} else {
					r.releaseTeamTurn(sessionID, target)
				}
			}
			defer release()
			_, runErr := r.runTurnWithOrigin(ctx, defs, session, flowtarget.Strip(input), blocks,
				[]activation{work},
				origin, time.Now().UTC(), nil, nil)
			// Free the slot before anything else: finishTurn starts its drain
			// before this goroutine's deferred release runs, so that drain can
			// see the target still reserved, treat it as busy and exit — leaving
			// the messages queued behind this one pending with nobody to serve
			// them. Drain again once the slot is actually free.
			release()
			defer func() { go r.drainQueuedInput(context.Background(), session.ID) }()
			if runErr != nil {
				logging.Error("run queued user input", map[string]any{
					"flow_session_id": session.ID,
					"error":           runErr.Error(),
				})
				if _, deadErr := r.markMessageDead(ctx, session, claimed, runErr.Error()); deadErr != nil {
					logging.Error("mark queued input dead", map[string]any{
						"flow_session_id": session.ID,
						"message_id":      claimed.MessageID,
						"error":           deadErr.Error(),
					})
				}
				return
			}
			// The message has now been served: record it the way every other
			// mailbox path does, so a reader of the event stream sees the
			// message reach its turn instead of stopping at "claimed".
			if _, deliverErr := r.deliverMessage(ctx, session, claimed, nil); deliverErr != nil {
				logging.Error("deliver queued input", map[string]any{
					"flow_session_id": session.ID,
					"message_id":      claimed.MessageID,
					"error":           deliverErr.Error(),
				})
			}
		}(defs, session, target, work, isolated, input, blocks, origin, claimed)
	}
}

// hasPendingUserInput reports whether a person is waiting to be served. A new
// work round must not start while one is pending: a follow-up question about
// work already running outranks starting more work.
func (r *Runtime) hasPendingUserInput(ctx context.Context, sessionID string) bool {
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, msg := range box {
		if msg.Kind == mailboxKindUser && msg.Status == types.MailboxPending {
			return true
		}
	}
	return false
}

// pendingUserInput returns the oldest stored user message whose Team is free
// to run it.
//
// The queue is ordered per Team: the oldest message for a busy Team stays at
// its head while messages for other Teams behind it may already run. The Team
// that is busy calls the drain again when its turn ends, so nothing is stranded.
func (r *Runtime) pendingUserInput(ctx context.Context, sessionID string) (types.MailboxMessage, types.FlowSession, bool) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	if session.Status == types.SessionWaitingApproval {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	// A running status with nothing live in this process is a crash leftover:
	// recovery owns it, and serving the queue here would mistake it for a turn.
	if session.Status == types.SessionRunning && !r.anyTurnBusy(sessionID) {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	defs := r.definitions.Snapshot()
	entry := ""
	if defs != nil {
		entry = defs.Flow.EntryTeamID
	}
	waiting := make(map[string]bool)
	if session.Status == types.SessionWaitingTool {
		if r.sessions != nil {
			if replay, replayErr := r.sessions.Replay(ctx, sessionID); replayErr == nil {
				for _, pending := range pendingTeamResumes(replay.Events) {
					waiting[pending.TeamID] = true
				}
			}
		}
		// waiting_tool with no Team recorded cannot say which Team is parked,
		// so nothing is run until the state resolves.
		if len(waiting) == 0 {
			return types.MailboxMessage{}, types.FlowSession{}, false
		}
	}
	blocked := make(map[string]bool)
	messages := sortedPendingUserInput(box)
	// A person's message outranks an event anywhere in the queue, not only on
	// the same Team: while any user message is still waiting, events wait even
	// when they belong to a Team that is free. An event is background work;
	// running it ahead of a person's question because another Team happens to
	// be busy is the queue jump this ordering exists to prevent.
	userWaiting := false
	for _, msg := range messages {
		if msg.Kind == mailboxKindUser {
			userWaiting = true
			break
		}
	}
	for _, msg := range messages {
		if msg.Kind == mailboxKindEvent && userWaiting {
			continue
		}
		target, _ := msg.Payload["target_team"].(string)
		target = strings.TrimSpace(target)
		if target == "" {
			target = entry
		}
		taskKey := payloadString(msg.Payload, "task_key")
		// A Team's own backlog stays in order: once one message for it has to
		// wait, later ones for the same Team wait as well. An isolated message is
		// ordered by its own instance, so the backlog key names it.
		queueKey := target
		if taskKey != "" {
			queueKey = target + "-" + taskKey
		}
		if blocked[queueKey] {
			continue
		}
		// A waiting Team or a busy instance holds the message back; an isolated
		// message is only held by its own instance.
		if waiting[target] || r.targetBusyFor(ctx, sessionID, target, taskKey) {
			blocked[queueKey] = true
			continue
		}
		return msg, session, true
	}
	return types.MailboxMessage{}, types.FlowSession{}, false
}

// dispatchParamsOf reads the dispatch values an event's mapping resolved to.
func dispatchParamsOf(payload map[string]any) map[string]string {
	raw, ok := payload["dispatch"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

// triggerOf reads the event identity a queued message carried. The mailbox
// stores plain JSON, so the struct comes back through one round trip.
func triggerOf(payload map[string]any) *types.TriggerInfo {
	raw, ok := payload["trigger"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var trigger types.TriggerInfo
	if err := json.Unmarshal(data, &trigger); err != nil {
		return nil
	}
	return &trigger
}
