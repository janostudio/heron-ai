package flow

import (
	"context"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// eventText builds the text an event hands the Team when the caller did not
// supply one. It names the event by its identity rather than dumping the whole
// payload: the payload reaches the turn through the dispatch mapping.
func eventText(in types.UserInput, trigger *types.TriggerInfo) string {
	if strings.TrimSpace(in.Text) != "" {
		return in.Text
	}
	if trigger == nil {
		return ""
	}
	kind := strings.TrimSpace(trigger.Type)
	if kind == "" {
		kind = "unspecified"
	}
	return fmt.Sprintf("event %s (source=%s, id=%s)", kind, trigger.Source, trigger.EventID)
}

// eventMatches reports whether one subscription accepts this event. Source is
// exact; Type is exact, or a prefix match when it ends with "*".
func eventMatches(sub types.FlowEventSub, trigger *types.TriggerInfo) bool {
	if trigger == nil {
		return false
	}
	if strings.TrimSpace(sub.On.Source) == "" || sub.On.Source != trigger.Source {
		return false
	}
	pattern := strings.TrimSpace(sub.On.Type)
	if pattern == "" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(trigger.Type, strings.TrimSuffix(pattern, "*"))
	}
	return trigger.Type == pattern
}

// eventFilterMatches evaluates the subscription's filter. The supported shape
// is a single field equality: PATH == VALUE, where PATH reads from "payload."
// or "trigger.".
func eventFilterMatches(filter string, trigger *types.TriggerInfo) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return true
	}
	parts := strings.SplitN(filter, "==", 2)
	if len(parts) != 2 {
		return false
	}
	value, ok := eventField(trigger, strings.TrimSpace(parts[0]))
	if !ok {
		return false
	}
	want := strings.TrimSpace(parts[1])
	want = strings.Trim(want, "\"'")
	return fmt.Sprint(value) == want
}

// eventField resolves one event field path against a trigger.
func eventField(trigger *types.TriggerInfo, path string) (any, bool) {
	if trigger == nil || path == "" {
		return nil, false
	}
	if rest, ok := strings.CutPrefix(path, "trigger."); ok {
		switch rest {
		case "source":
			return trigger.Source, trigger.Source != ""
		case "event_id":
			return trigger.EventID, trigger.EventID != ""
		case "type":
			return trigger.Type, trigger.Type != ""
		case "fired_at":
			return trigger.FiredAt, trigger.FiredAt != ""
		case "kind":
			return trigger.Kind, trigger.Kind != ""
		}
		return nil, false
	}
	rest, ok := strings.CutPrefix(path, "payload.")
	if !ok {
		return nil, false
	}
	if trigger.Payload == nil {
		return nil, false
	}
	current := any(trigger.Payload)
	for _, segment := range strings.Split(rest, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := object[segment]
		if !exists {
			return nil, false
		}
		current = next
	}
	return current, current != nil
}

// resolveEventDispatch maps a subscription's dispatch expression onto the
// event. A path that does not resolve is left out on purpose: the command call
// then fails on the missing dispatch param, naming it, instead of running with
// an empty value.
func resolveEventDispatch(mapping map[string]string, trigger *types.TriggerInfo) map[string]string {
	if len(mapping) == 0 {
		return nil
	}
	out := make(map[string]string, len(mapping))
	for key, path := range mapping {
		value, ok := eventField(trigger, strings.TrimSpace(path))
		if !ok {
			continue
		}
		out[key] = fmt.Sprint(value)
	}
	return out
}

// matchingEventSubs returns the subscriptions an event matched and passed the
// filter for.
func matchingEventSubs(subs []types.FlowEventSub, trigger *types.TriggerInfo) []types.FlowEventSub {
	matched := make([]types.FlowEventSub, 0, len(subs))
	for _, sub := range subs {
		if !eventMatches(sub, trigger) {
			continue
		}
		if !eventFilterMatches(sub.Filter, trigger) {
			continue
		}
		matched = append(matched, sub)
	}
	return matched
}

// EnqueueEvent accepts one external event delivery: it records the delivery,
// matches it against the Flow's events, claims the idempotency key once, and
// starts (or queues) every matching subscription's turn.
//
// async mirrors SubmitUserInput: with async true each turn is accepted and runs
// in the background, and the result only says the event was taken.
func (r *Runtime) EnqueueEvent(ctx context.Context, sessionID string, in types.UserInput, async bool) (types.FlowTurnResult, error) {
	done := trackTurn()
	defer done()
	if err := types.ValidateTrigger(in.Origin, in.Trigger); err != nil {
		return types.FlowTurnResult{}, err
	}
	in.Origin = r.originOf(in)
	if in.Origin != turnOriginEvent && in.Origin != turnOriginSchedule {
		return types.FlowTurnResult{}, fmt.Errorf("event delivery requires origin %q or %q", turnOriginEvent, turnOriginSchedule)
	}
	return r.handleEventInput(ctx, sessionID, in, async)
}

// originOf reads the origin an input asked for, defaulting to the user origin.
func (r *Runtime) originOf(in types.UserInput) string {
	if strings.TrimSpace(in.Origin) == "" {
		if in.Trigger != nil {
			if kind := strings.TrimSpace(in.Trigger.Kind); kind != "" {
				return kind
			}
			return turnOriginEvent
		}
		return turnOriginUser
	}
	return in.Origin
}

// handleEventInput is the delivery path of an external event. A delivery is
// matched against the Flow's events first, so an event nobody subscribed to
// leaves a filtered trace and does not consume its idempotency key; a matched
// event is claimed once and runs every matching subscription's turn.
//
// The consumed record is written after the message was accepted (queued or
// started), not before: a process that dies before accepting the message leaves
// the key unclaimed, so the provider's redelivery runs the event instead of
// being answered as a duplicate nobody ever ran.
func (r *Runtime) handleEventInput(ctx context.Context, sessionID string, in types.UserInput, async bool) (types.FlowTurnResult, error) {
	metrics.Inc(metricEventsReceived)
	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		return types.FlowTurnResult{}, err
	}
	trigger := in.Trigger
	if trigger == nil {
		return types.FlowTurnResult{}, fmt.Errorf("origin %q requires a trigger", in.Origin)
	}
	if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventEventReceived, FlowSessionID: sessionID},
		Payload: map[string]any{
			"origin":   in.Origin,
			"source":   trigger.Source,
			"event_id": trigger.EventID,
			"type":     trigger.Type,
		},
	}); err != nil {
		return types.FlowTurnResult{}, err
	}
	defs := r.definitions.Snapshot()
	var subs []types.FlowEventSub
	if defs != nil {
		subs = defs.Flow.Events
	}
	matched := matchingEventSubs(subs, trigger)
	if len(matched) == 0 {
		metrics.Inc(metricEventsFiltered)
		r.recordEventTrace(ctx, sessionID, types.EventEventFiltered, in, nil)
		return types.FlowTurnResult{Session: session}, nil
	}
	if duplicate, err := r.eventAlreadyConsumed(ctx, trigger); err != nil {
		return types.FlowTurnResult{}, err
	} else if duplicate {
		metrics.Inc(metricEventsDuplicate)
		r.recordEventTrace(ctx, sessionID, types.EventEventDuplicate, in, nil)
		return types.FlowTurnResult{Session: session, Duplicate: true}, nil
	}
	if !r.markEventInflight(trigger) {
		metrics.Inc(metricEventsDuplicate)
		r.recordEventTrace(ctx, sessionID, types.EventEventDuplicate, in, nil)
		return types.FlowTurnResult{Session: session, Duplicate: true}, nil
	}
	defer r.clearEventInflight(trigger)

	var last types.FlowTurnResult
	turnID := ""
	for _, sub := range matched {
		subIn := types.UserInput{
			Text:           eventText(in, trigger),
			Blocks:         in.Blocks,
			Team:           sub.Team,
			Origin:         in.Origin,
			Trigger:        trigger,
			DispatchParams: resolveEventDispatch(sub.Dispatch, trigger),
		}
		var result types.FlowTurnResult
		if async {
			result, err = r.submitUserInput(ctx, sessionID, subIn)
		} else {
			result, err = r.handleUserInput(ctx, sessionID, subIn)
		}
		if err != nil {
			// Matched but not started: the subscription's turn was refused at
			// entry (a dependency with no output, a target that cannot run).
			// Record it so a delivery that ran nobody is still explainable
			// from the stream, then hand the failure back to the caller.
			r.recordEventTrace(ctx, sessionID, types.EventEventSkipped, in, map[string]any{
				"team":   sub.Team,
				"reason": err.Error(),
			})
			logging.Error("event turn failed", map[string]any{
				"flow_session_id": sessionID,
				"source":          trigger.Source,
				"event_id":        trigger.EventID,
				"error":           err.Error(),
			})
			return types.FlowTurnResult{Session: session}, err
		}
		if result.Turn.ID != "" {
			turnID = result.Turn.ID
		}
		last = result
	}
	if r.eventDedupe != nil {
		if markErr := r.eventDedupe.Mark(ctx, trigger.Source, trigger.EventID, sessionID, turnID); markErr != nil {
			logging.Error("mark event consumed", map[string]any{
				"flow_session_id": sessionID,
				"source":          trigger.Source,
				"event_id":        trigger.EventID,
				"error":           markErr.Error(),
			})
		}
	}
	return last, nil
}

// recordEventTrace writes one session.event.* trace for a delivery that did not
// start a turn.
func (r *Runtime) recordEventTrace(ctx context.Context, sessionID, eventType string, in types.UserInput, extra map[string]any) {
	if in.Trigger == nil {
		return
	}
	payload := map[string]any{
		"origin":   in.Origin,
		"source":   in.Trigger.Source,
		"event_id": in.Trigger.EventID,
		"type":     in.Trigger.Type,
	}
	for key, value := range extra {
		payload[key] = value
	}
	if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID},
		Payload:     payload,
	}); err != nil {
		logging.Error("record event trace", map[string]any{
			"flow_session_id": sessionID,
			"type":            eventType,
			"error":           err.Error(),
		})
	}
}

// eventAlreadyConsumed reports whether the idempotency key was already used.
func (r *Runtime) eventAlreadyConsumed(ctx context.Context, trigger *types.TriggerInfo) (bool, error) {
	if r.eventDedupe == nil {
		return false, nil
	}
	return r.eventDedupe.Seen(ctx, trigger.Source, trigger.EventID)
}

// markEventInflight claims the in-process processing slot of one event so two
// deliveries of the same event arriving together cannot both start turns.
func (r *Runtime) markEventInflight(trigger *types.TriggerInfo) bool {
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	if r.eventInflight == nil {
		r.eventInflight = make(map[string]bool)
	}
	key := trigger.Source + "\x00" + trigger.EventID
	if r.eventInflight[key] {
		return false
	}
	r.eventInflight[key] = true
	return true
}

func (r *Runtime) clearEventInflight(trigger *types.TriggerInfo) {
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	delete(r.eventInflight, trigger.Source+"\x00"+trigger.EventID)
}
