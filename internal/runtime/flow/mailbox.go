package flow

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// mailbox events carry the full message under payload["message"], mirroring the
// payload:{"record": record} convention used elsewhere in this package. Every
// state transition re-emits the whole message with an incremented Revision, so
// a reader can fold the event stream into the current state of each message
// without any side-channel.
const mailboxPayloadKey = "message"

// mailboxDeltaKey carries the payload keys a state event adds. Only the
// enqueued event writes the whole message: every later transition changes the
// status and adds at most a result or a reason, so repeating the payload (the
// dispatched prompt, the produced result) on each of them stores the same bytes
// three times per message and makes every replay read them again.
const mailboxDeltaKey = "payload_delta"

// mailboxMessageKind identifies the two message flavours: dispatched work and
// its result.
const (
	mailboxKindWork   = "work"
	mailboxKindResult = "result"
)

// enqueueWorkMessage records a dispatched work message (a team handing work to
// a mailbox) and returns it. It is a fresh message: Status pending, Revision 0.
//
// The event is written without any lock, matching appendSessionEvent's style:
// callers are responsible for ordering their own writes.
func (r *Runtime) enqueueWorkMessage(
	ctx context.Context,
	session types.FlowSession,
	causeTurn types.FlowTurn,
	to types.MailboxAddress,
	payload map[string]any,
) (types.MailboxMessage, error) {
	return r.enqueueMessage(ctx, session, causeTurn, to, mailboxKindWork, payload)
}

// enqueueResultMessage records a result message (a dispatched Team reporting
// back to the entry Team) and returns it.
func (r *Runtime) enqueueResultMessage(
	ctx context.Context,
	session types.FlowSession,
	causeTurn types.FlowTurn,
	to types.MailboxAddress,
	payload map[string]any,
) (types.MailboxMessage, error) {
	return r.enqueueMessage(ctx, session, causeTurn, to, mailboxKindResult, payload)
}

func (r *Runtime) enqueueMessage(
	ctx context.Context,
	session types.FlowSession,
	causeTurn types.FlowTurn,
	to types.MailboxAddress,
	kind string,
	payload map[string]any,
) (types.MailboxMessage, error) {
	now := time.Now().UTC()
	msg := types.MailboxMessage{
		MessageID:       newID("mb"),
		FlowSessionID:   session.ID,
		To:              to,
		Kind:            kind,
		Payload:         payload,
		CauseFlowTurnID: causeTurn.ID,
		Status:          types.MailboxPending,
		Revision:        0,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := r.appendMailboxEvent(ctx, types.EventMailboxMessageEnqueued, session, causeTurn, msg, nil); err != nil {
		return types.MailboxMessage{}, err
	}
	// The payload is deliberately not logged: it can carry dispatched prompts.
	logging.Debug("mailbox message enqueued", map[string]any{
		"message_id":         msg.MessageID,
		"kind":               kind,
		"flow_session_id":    session.ID,
		"from_team":          msg.From.TeamID,
		"to_team":            msg.To.TeamID,
		"to_agent":           msg.To.AgentID,
		"cause_flow_turn_id": msg.CauseFlowTurnID,
	})
	return msg, nil
}

// claimMessage marks a message claimed (a turn has picked it up to execute),
// Revision+1, and returns the updated message.
func (r *Runtime) claimMessage(
	ctx context.Context,
	session types.FlowSession,
	msg types.MailboxMessage,
) (types.MailboxMessage, error) {
	msg.Status = types.MailboxClaimed
	msg.Revision++
	msg.UpdatedAt = time.Now().UTC()
	if err := r.appendMailboxEvent(ctx, types.EventMailboxMessageClaimed, session, types.FlowTurn{}, msg, map[string]any{}); err != nil {
		return types.MailboxMessage{}, err
	}
	logging.Debug("mailbox message claimed", map[string]any{
		"message_id":      msg.MessageID,
		"flow_session_id": session.ID,
		"to_team":         msg.To.TeamID,
		"status":          string(msg.Status),
		"revision":        msg.Revision,
	})
	return msg, nil
}

// deliverMessage marks a message delivered (consumed, and it produced a result),
// Revision+1. The optional result is recorded on the message so the folded state
// carries the produced output.
func (r *Runtime) deliverMessage(
	ctx context.Context,
	session types.FlowSession,
	msg types.MailboxMessage,
	result map[string]any,
) (types.MailboxMessage, error) {
	msg.Status = types.MailboxDelivered
	msg.Revision++
	msg.UpdatedAt = time.Now().UTC()
	delta := map[string]any{}
	if result != nil {
		if msg.Payload == nil {
			msg.Payload = map[string]any{}
		}
		msg.Payload["result"] = result
		delta["result"] = result
	}
	if err := r.appendMailboxEvent(ctx, types.EventMailboxMessageDelivered, session, types.FlowTurn{}, msg, delta); err != nil {
		return types.MailboxMessage{}, err
	}
	logging.Debug("mailbox message delivered", map[string]any{
		"message_id":      msg.MessageID,
		"flow_session_id": session.ID,
		"to_team":         msg.To.TeamID,
		"status":          string(msg.Status),
		"revision":        msg.Revision,
		"has_result":      result != nil,
	})
	return msg, nil
}

// markMessageDead marks a message dead (failed, retry limit exceeded) with the
// reason recorded on the message, Revision+1.
func (r *Runtime) markMessageDead(
	ctx context.Context,
	session types.FlowSession,
	msg types.MailboxMessage,
	reason string,
) (types.MailboxMessage, error) {
	msg.Status = types.MailboxDead
	msg.Revision++
	msg.UpdatedAt = time.Now().UTC()
	delta := map[string]any{}
	if strings.TrimSpace(reason) != "" {
		if msg.Payload == nil {
			msg.Payload = map[string]any{}
		}
		msg.Payload["dead_reason"] = reason
		delta["dead_reason"] = reason
	}
	if err := r.appendMailboxEvent(ctx, types.EventMailboxMessageDead, session, types.FlowTurn{}, msg, delta); err != nil {
		return types.MailboxMessage{}, err
	}
	logging.Debug("mailbox message dead", map[string]any{
		"message_id":      msg.MessageID,
		"flow_session_id": session.ID,
		"to_team":         msg.To.TeamID,
		"status":          string(msg.Status),
		"revision":        msg.Revision,
		"reason":          reason,
	})
	return msg, nil
}

// appendMailboxEvent writes one mailbox event. The address-derived header fields
// (TeamID) come from the message; claimed/delivered/dead carry an empty cause
// turn this step (a later step fills in the acting team/turn).
// delta nil writes the whole message (the enqueued event, which no earlier
// event carries); a non-nil delta writes the state without the payload and the
// payload keys this transition added.
func (r *Runtime) appendMailboxEvent(
	ctx context.Context,
	eventType string,
	session types.FlowSession,
	causeTurn types.FlowTurn,
	msg types.MailboxMessage,
	delta map[string]any,
) error {
	written := msg
	if delta != nil {
		written.Payload = nil
	}
	payload := map[string]any{mailboxPayloadKey: written}
	if len(delta) > 0 {
		payload[mailboxDeltaKey] = delta
	}
	return r.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: session.ID,
			FlowTurnID:    causeTurn.ID,
			TeamID:        msg.To.TeamID,
		},
		Payload: payload,
	})
}

// loadMailbox replays a session's flow events and folds them into the current
// state of every mailbox message, keyed by MessageID.
//
// The fold is deterministic and independent of event arrival order: for each
// MessageID the highest Revision wins, and a Revision tie is broken by the
// larger event Seq. It reads the same flow.jsonl the events were written to.
func (r *Runtime) loadMailbox(ctx context.Context, sessionID string) (map[string]types.MailboxMessage, error) {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	box := foldMailbox(events)

	// One summary per fold, not one per message: this is the view an operator
	// needs to see an inbox backing up, and it costs a single pass over the
	// folded result rather than a log line per event.
	counts := mailboxStatusCounts(box)
	logging.Debug("mailbox folded", map[string]any{
		"flow_session_id": sessionID,
		"event_count":     len(events),
		"message_count":   len(box),
		"pending":         counts[types.MailboxPending],
		"claimed":         counts[types.MailboxClaimed],
		"delivered":       counts[types.MailboxDelivered],
		"dead":            counts[types.MailboxDead],
	})
	return box, nil
}

// mailboxStatusCounts tallies a folded mailbox by status, for diagnostics.
func mailboxStatusCounts(box map[string]types.MailboxMessage) map[types.MailboxMessageStatus]int {
	counts := make(map[types.MailboxMessageStatus]int, len(box))
	for _, msg := range box {
		counts[msg.Status]++
	}
	return counts
}

// oldestPendingUserInput picks the message to serve next.
//
// The mailbox is a map, so iterating it is random. Taking "the first pending
// user message I see" therefore served a backlog in whatever order the runtime
// happened to observe — three questions asked in a row could be answered three,
// one, two. The order has to be explicit, and it has to match listInbox: oldest
// first, MessageID as the tiebreaker.
func oldestPendingUserInput(box map[string]types.MailboxMessage) (types.MailboxMessage, bool) {
	var oldest types.MailboxMessage
	found := false
	for _, msg := range box {
		if msg.Kind != mailboxKindUser || msg.Status != types.MailboxPending {
			continue
		}
		if !found || mailboxOlder(msg, oldest) {
			oldest = msg
			found = true
		}
	}
	return oldest, found
}

// sortedPendingUserInput returns every pending user message and, after them,
// every pending event message. Oldest first within each kind: a person waiting
// is served before an external event that arrived alongside them.
func sortedPendingUserInput(box map[string]types.MailboxMessage) []types.MailboxMessage {
	out := make([]types.MailboxMessage, 0, len(box))
	for _, msg := range box {
		if msg.Status != types.MailboxPending {
			continue
		}
		if msg.Kind != mailboxKindUser && msg.Kind != mailboxKindEvent {
			continue
		}
		out = append(out, msg)
	}
	sort.Slice(out, func(i, j int) bool {
		if rankI, rankJ := queueKindRank(out[i].Kind), queueKindRank(out[j].Kind); rankI != rankJ {
			return rankI < rankJ
		}
		return mailboxOlder(out[i], out[j])
	})
	return out
}

// queueKindRank orders the queue kinds: a person before an event.
func queueKindRank(kind string) int {
	if kind == mailboxKindEvent {
		return 1
	}
	return 0
}

// mailboxOlder reports whether a arrived before b.
func mailboxOlder(a, b types.MailboxMessage) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.MessageID < b.MessageID
}

// listInbox returns the pending messages addressed to `to`, ordered by
// CreatedAt ascending with MessageID as a stable tiebreaker.
func (r *Runtime) listInbox(ctx context.Context, sessionID string, to types.MailboxAddress) ([]types.MailboxMessage, error) {
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var inbox []types.MailboxMessage
	for _, msg := range box {
		if msg.Status != types.MailboxPending {
			continue
		}
		// Queued user and event input belongs to drainQueuedInput: the async
		// dispatcher would otherwise run it as dispatched work, without the
		// origin and dispatch values it carries.
		if msg.Kind == mailboxKindUser || msg.Kind == mailboxKindEvent {
			continue
		}
		if !sameAddress(msg.To, to) {
			continue
		}
		inbox = append(inbox, msg)
	}
	sort.Slice(inbox, func(i, j int) bool {
		if !inbox[i].CreatedAt.Equal(inbox[j].CreatedAt) {
			return inbox[i].CreatedAt.Before(inbox[j].CreatedAt)
		}
		return inbox[i].MessageID < inbox[j].MessageID
	})
	return inbox, nil
}

// replayFlowEvents returns the session's events sorted by Seq ascending. A
// session that has never written a flow.jsonl is treated as empty rather than
// an error, so loadMailbox on a fresh session yields an empty mailbox.
func (r *Runtime) replayFlowEvents(ctx context.Context, sessionID string) ([]storage.SessionEvent, error) {
	if r.sessions == nil {
		return nil, errors.New("session writer is nil")
	}
	started := time.Now()
	replay, err := r.sessions.Replay(ctx, sessionID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Folding the whole event file is the hot path this engine accepted on
	// purpose: sessions here stay in the low hundreds of events, where a full
	// replay costs under a millisecond. Reading incrementally needs a store that
	// can read from an offset, and that trade is only worth making with evidence.
	// This line is the evidence: if it starts reporting thousands of events or
	// tens of milliseconds, that is the signal to change the store.
	logging.Debug("session events replayed", map[string]any{
		"flow_session_id": sessionID,
		"events":          len(replay.Events),
		"duration_ms":     time.Since(started).Milliseconds(),
	})
	events := make([]storage.SessionEvent, len(replay.Events))
	copy(events, replay.Events)
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].Seq < events[j].Seq
	})
	return events, nil
}

// sameAddress reports whether two mailbox addresses are equal. Empty fields are
// compared literally: a team-level inbox (AgentID "") is distinct from any
// agent-level inbox.
func sameAddress(a, b types.MailboxAddress) bool {
	return a.TeamID == b.TeamID && a.AgentID == b.AgentID
}

// mailboxStateEventTypes mirrors the mailbox lifecycle events; only these carry
// a payload["message"] the fold understands.
var mailboxStateEventTypes = map[string]bool{
	types.EventMailboxMessageEnqueued:  true,
	types.EventMailboxMessageClaimed:   true,
	types.EventMailboxMessageDelivered: true,
	types.EventMailboxMessageDead:      true,
}

// foldMailbox folds a globally-ordered event slice into the per-message current
// state. It is the pure core of loadMailbox: given the same multiset of events
// it returns the same result no matter what order they are presented in.
//
// The payload is accumulated across a message's events instead of being taken
// from the latest one: only the enqueued event carries the whole payload, and
// each later transition adds its own keys. A message written by an older build
// carries the whole payload on every event, and merging those in Revision order
// yields the same map the newest one held.
func foldMailbox(events []storage.SessionEvent) map[string]types.MailboxMessage {
	type state struct {
		msg     types.MailboxMessage
		rev     int
		seq     int64
		payload map[string]any
	}
	grouped := map[string][]state{}
	for _, event := range events {
		if !mailboxStateEventTypes[event.Type] {
			continue
		}
		msg, ok := decodeMailboxMessage(event.Payload)
		if !ok || msg.MessageID == "" {
			continue
		}
		payload := msg.Payload
		if delta, hasDelta := decodeMailboxDelta(event.Payload); hasDelta {
			payload = delta
		}
		grouped[msg.MessageID] = append(grouped[msg.MessageID], state{
			msg: msg, rev: msg.Revision, seq: event.Seq, payload: payload,
		})
	}
	out := make(map[string]types.MailboxMessage, len(grouped))
	for id, states := range grouped {
		sort.SliceStable(states, func(i, j int) bool {
			if states[i].rev != states[j].rev {
				return states[i].rev < states[j].rev
			}
			return states[i].seq < states[j].seq
		})
		payload := map[string]any{}
		for _, item := range states {
			for key, value := range item.payload {
				payload[key] = value
			}
		}
		msg := states[len(states)-1].msg
		if len(payload) > 0 {
			msg.Payload = payload
		}
		out[id] = msg
	}
	return out
}

// decodeMailboxDelta reads the payload keys a state event adds. The second
// result is false for an event written before deltas existed; those carry the
// whole payload on the message itself.
func decodeMailboxDelta(payload map[string]any) (map[string]any, bool) {
	if payload == nil {
		return nil, false
	}
	raw, ok := payload[mailboxDeltaKey]
	if !ok {
		return nil, false
	}
	switch value := raw.(type) {
	case map[string]any:
		return value, true
	case nil:
		return nil, true
	default:
		return nil, true
	}
}

// decodeMailboxMessage pulls the MailboxMessage out of an event payload. The
// event is JSON-round-tripped on the way off disk, so the value arrives as a
// generic map; re-marshalling it back into the typed struct is the canonical
// decode.
func decodeMailboxMessage(payload map[string]any) (types.MailboxMessage, bool) {
	if payload == nil {
		return types.MailboxMessage{}, false
	}
	raw, ok := payload[mailboxPayloadKey]
	if !ok {
		return types.MailboxMessage{}, false
	}
	msg, err := decodeMailboxValue(raw)
	if err != nil {
		return types.MailboxMessage{}, false
	}
	return msg, true
}

// decodeMailboxValue re-marshals an arbitrary decoded JSON value back into a
// MailboxMessage. Events read straight from memory hold the typed struct, events
// read from JSONL hold a generic map; the round-trip handles both.
func decodeMailboxValue(raw any) (types.MailboxMessage, error) {
	switch v := raw.(type) {
	case types.MailboxMessage:
		return v, nil
	case map[string]any:
		data, err := json.Marshal(v)
		if err != nil {
			return types.MailboxMessage{}, err
		}
		var msg types.MailboxMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return types.MailboxMessage{}, err
		}
		return msg, nil
	default:
		data, err := json.Marshal(raw)
		if err != nil {
			return types.MailboxMessage{}, err
		}
		var msg types.MailboxMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return types.MailboxMessage{}, err
		}
		return msg, nil
	}
}
