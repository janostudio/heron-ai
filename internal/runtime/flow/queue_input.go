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

// How long a drain waits for the turn that woke it to finish unwinding.
const (
	drainWaitInterval = 100 * time.Millisecond
	drainWaitAttempts = 20
)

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
// caller can also push it into a running turn's inbox (see steerUserInput).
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
	msg, err := r.enqueueMessage(ctx, session, types.FlowTurn{},
		types.MailboxAddress{TeamID: target},
		mailboxKindUser,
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

// drainQueuedInput runs the next stored user message, if any.
//
// It is called after a turn finishes, in its own goroutine: the finished turn
// still holds the caller's lock, and starting the next one inline would either
// recurse or deadlock. The lock is taken here so two drains cannot start two
// turns at once.
func (r *Runtime) drainQueuedInput(ctx context.Context, sessionID string) {
	defer r.resumeLock(sessionID)()

	for {
		next, session, ok := r.pendingUserInput(ctx, sessionID)
		if !ok {
			// Two reasons to be here: nothing is queued, or the session's
			// stored state has not reached a runnable one yet — the end event
			// is written before the turn's status is folded back into the
			// session, and this goroutine starts in that window. Only the
			// second is worth waiting for: nobody else calls this function, so
			// returning now strands the message.
			if !r.hasPendingUserInput(ctx, sessionID) {
				return
			}
			for attempt := 0; attempt < drainWaitAttempts; attempt++ {
				select {
				case <-ctx.Done():
					return
				case <-time.After(drainWaitInterval):
				}
				if next, session, ok = r.pendingUserInput(ctx, sessionID); ok {
					break
				}
				if !r.hasPendingUserInput(ctx, sessionID) {
					return
				}
			}
			if !ok {
				logging.Warn("queued user input still blocked after waiting", map[string]any{
					"flow_session_id": sessionID,
				})
				return
			}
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
		if _, err := r.runTurnWithOrigin(ctx, defs, session, flowtarget.Strip(input), blocks,
			[]activation{{teamID: target, force: aimed}},
			turnOriginUser, time.Now().UTC(), nil, nil); err != nil {
			logging.Error("run queued user input", map[string]any{
				"flow_session_id": sessionID,
				"error":           err.Error(),
			})
			return
		}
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

// pendingUserInput returns the oldest stored user message, if nothing is in
// flight to hold it back.
func (r *Runtime) pendingUserInput(ctx context.Context, sessionID string) (types.MailboxMessage, types.FlowSession, bool) {
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	// A live turn of this process holds the queue regardless of what the stored
	// status says: cancelling writes the status before the turn unwinds, so the
	// two disagree for as long as the cancellation takes to reach the model call.
	if r.isTurnRunning(sessionID) {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	// Only a session with something in flight refuses the queued turn. Every
	// other status means nothing is running: idle and created have no turn yet,
	// and cancelled / failed / completed / interrupted are terminal states a
	// session never leaves on its own — a message queued behind one of those is
	// served here or never.
	switch session.Status {
	case types.SessionRunning, types.SessionWaitingTool, types.SessionWaitingApproval:
		// Still running, or parked on work this drain cannot collect: the
		// current turn calls us again when it ends.
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	msg, ok := oldestPendingUserInput(box)
	if !ok {
		return types.MailboxMessage{}, types.FlowSession{}, false
	}
	return msg, session, true
}
