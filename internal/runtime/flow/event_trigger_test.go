package flow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// eventTurnRecorder records the origin, dispatch values and origin block each
// Team turn was given, so the tests can assert what the event actually reached.
type eventTurnRecorder struct {
	mu      sync.Mutex
	origins []string
	turns   []types.TeamTurnRequest
}

func (r *eventTurnRecorder) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.mu.Lock()
	r.origins = append(r.origins, req.FlowTurn.Origin)
	r.turns = append(r.turns, req)
	r.mu.Unlock()
	req.TeamTurn.StopReason = types.StopEndTurn
	return types.TeamTurnResult{Turn: req.TeamTurn, Reply: "ok", Next: &types.Route{Action: types.NextProceed}}, nil
}

func (r *eventTurnRecorder) recorded() []types.TeamTurnRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]types.TeamTurnRequest, len(r.turns))
	copy(out, r.turns)
	return out
}

func eventDefinitions() *types.Definitions {
	defs := testDefinitions()
	defs.Flow.Teams["default"] = types.FlowTeamBinding{
		ID: "default", TeamID: "default-team", Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Flow.Events = []types.FlowEventSub{{
		ID:     "pr-review",
		On:     types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
		Team:   "default",
		Filter: "payload.number == 143",
		Dispatch: map[string]string{
			"number":   "payload.number",
			"event_id": "trigger.event_id",
			"comment":  "payload.comment",
		},
	}}
	return defs
}

type eventFixture struct {
	rt      *Runtime
	rec     *eventTurnRecorder
	store   *storage.FileStoreImpl
	session types.FlowSession
}

func newEventFixture(t *testing.T) *eventFixture {
	t.Helper()
	store := storage.NewFileStore(quietTempDir(t))
	rec := &eventTurnRecorder{}
	writer := storage.NewJSONLSessionWriter(store)
	rt := newTestRuntime(eventDefinitions(), rec, writer, nil)
	rt.SetEventDedupe(NewFileEventDedupe(store))
	session := seedMailboxSession(t, rt, "fs-event", types.SessionIdle)
	return &eventFixture{rt: rt, rec: rec, store: store, session: session}
}

func eventInput(source, eventID, eventType string, payload map[string]any) types.UserInput {
	return types.UserInput{
		Text:   "",
		Origin: "event",
		Trigger: &types.TriggerInfo{
			Kind: "event", Source: source, EventID: eventID, Type: eventType, Payload: payload,
		},
	}
}

func (f *eventFixture) consumedCount(t *testing.T) int {
	t.Helper()
	data, err := f.store.Read(consumedEventsPath)
	if err != nil {
		if os.IsNotExist(err) || strings.Contains(err.Error(), "file not found") {
			return 0
		}
		require.NoError(t, err)
	}
	lines := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines++
		}
	}
	return lines
}

func (f *eventFixture) eventsOfType(t *testing.T, eventType string) []map[string]any {
	t.Helper()
	events, err := f.rt.replayFlowEvents(t.Context(), f.session.ID)
	require.NoError(t, err)
	var out []map[string]any
	for _, event := range events {
		if event.Type == eventType {
			out = append(out, event.Payload)
		}
	}
	return out
}

// AC-1: a redelivery of a consumed event is a duplicate: no turn starts, the
// consumed log keeps one row, and the duplicate is recorded on the session.
func TestEnqueueEventRedeliveryIsDuplicate(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	in := eventInput("gh", "evt-1", "pull_request.review_comment.created", map[string]any{"number": 143, "comment": "hi"})

	first, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.False(t, first.Duplicate)
	require.Equal(t, 1, f.consumedCount(t), "the first delivery claims the idempotency key")

	second, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.True(t, second.Duplicate, "the redelivery must be answered as a duplicate")
	require.Equal(t, 1, f.consumedCount(t))
	require.Len(t, f.rec.recorded(), 1, "a duplicate must not start a second turn")
	require.Len(t, f.eventsOfType(t, types.EventEventDuplicate), 1, "the duplicate leaves a trace")
}

// AC-4: a filtered delivery leaves a filtered trace, starts nothing and does not
// claim the idempotency key — the same event delivered again is still filtered.
func TestEnqueueEventUnmatchedIsFilteredAndNotConsumed(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	// Wrong type: the pattern is pull_request.review_comment.*
	wrongType := eventInput("gh", "evt-4", "pull_request.edited", map[string]any{"number": 143})
	_, err := f.rt.EnqueueEvent(ctx, f.session.ID, wrongType, false)
	require.NoError(t, err)
	// Right type, failing filter.
	wrongFilter := eventInput("gh", "evt-4", "pull_request.review_comment.created", map[string]any{"number": 200})
	_, err = f.rt.EnqueueEvent(ctx, f.session.ID, wrongFilter, false)
	require.NoError(t, err)
	// Same id again, still filtered rather than duplicate.
	_, err = f.rt.EnqueueEvent(ctx, f.session.ID, wrongFilter, false)
	require.NoError(t, err)

	require.Equal(t, 0, f.consumedCount(t), "an unmatched event must not consume its key")
	require.Empty(t, f.rec.recorded(), "nothing may run for an unmatched event")
	filtered := f.eventsOfType(t, types.EventEventFiltered)
	require.Len(t, filtered, 3)
	require.Equal(t, "evt-4", filtered[0]["event_id"])
}

// AC-5 + AC-6 + AC-7: a matched event starts a turn whose origin is "event", whose
// dispatch values resolve the mapped fields, and whose origin block names the
// event; a dispatch path that does not resolve is left out so the command fails
// on the named param instead of running with an empty value.
func TestEnqueueEventStartsEventTurnWithDispatch(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	in := eventInput("gh", "evt-6", "pull_request.review_comment.created",
		map[string]any{"number": 143, "comment": "tail ran twice"})

	result, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.False(t, result.Duplicate)
	require.Equal(t, "event", result.Turn.Origin)

	turns := f.rec.recorded()
	require.Len(t, turns, 1)
	require.Equal(t, "event", turns[0].FlowTurn.Origin)
	require.Equal(t, map[string]string{
		"number":   "143",
		"event_id": "evt-6",
		"comment":  "tail ran twice",
	}, turns[0].DispatchParams)

	var originBlock *types.ContextBlock
	for i := range turns[0].ContextBlocks {
		if turns[0].ContextBlocks[i].Kind == types.ContextBlockTurnOrigin {
			originBlock = &turns[0].ContextBlocks[i]
		}
	}
	require.NotNil(t, originBlock, "an event turn carries the turn-origin block")
	require.Contains(t, originBlock.Text, "event —")
	require.Contains(t, originBlock.Text, "source=gh")
	require.Contains(t, originBlock.Text, "type=pull_request.review_comment.created")
	require.Contains(t, originBlock.Text, "silent")
}

// AC-2 + AC-3: an event arriving on a session that cannot take a turn now is
// queued as an event message, and the drain runs user messages before events.
func TestEventQueuesWhileBusyAndDrainsAfterUser(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()

	// A live turn in this process makes the session busy for the entry Team.
	_, clear := f.rt.markTurnRunning(ctx, f.session.ID)
	defer clear()

	// Queue a user message first, then an event: both wait.
	queuedUser, err := f.rt.queueUserInput(ctx, f.session, types.UserInput{Text: "person first"})
	require.NoError(t, err)
	require.True(t, queuedUser.Queued)

	in := eventInput("gh", "evt-3", "pull_request.review_comment.created",
		map[string]any{"number": 143, "comment": "queued"})
	queuedEvent, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.True(t, queuedEvent.Queued, "a busy session accepts the event into the mailbox")

	box, err := f.rt.loadMailbox(ctx, f.session.ID)
	require.NoError(t, err)
	kinds := map[string]int{}
	for _, msg := range box {
		if msg.Status == types.MailboxPending {
			kinds[msg.Kind]++
		}
	}
	require.Equal(t, 1, kinds[mailboxKindUser])
	require.Equal(t, 1, kinds[mailboxKindEvent])

	// The event message must not be grabbed by the dispatch path: the inbox of
	// the entry Team sees only work/result messages.
	inbox, err := f.rt.listInbox(ctx, f.session.ID, types.MailboxAddress{TeamID: "default"})
	require.NoError(t, err)
	require.Empty(t, inbox, "the dispatcher must not pick up queued user or event input")
	target, _, err := f.rt.nextWakingTeam(ctx, f.session.ID)
	require.NoError(t, err)
	require.Empty(t, target, "the mailbox wake-up must not pick up queued user or event input")

	clear()
	// Drain: the user turn runs before the event turn.
	f.rt.drainQueuedInput(ctx, f.session.ID)
	require.Eventually(t, func() bool {
		origins := []string{}
		for _, turn := range f.rec.recorded() {
			origins = append(origins, turn.FlowTurn.Origin)
		}
		return len(origins) == 2 && origins[0] == "user" && origins[1] == "event"
	}, 5*time.Second, 10*time.Millisecond, "user first, event second")
}

// AC-8: an ordinary user message on a parked session keeps its refusal; only an
// event is accepted into the queue.
func TestUserInputStillRejectedWhileWaitingApproval(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	approvalSession := seedMailboxSession(t, f.rt, "fs-approval", types.SessionWaitingApproval)

	_, err := f.rt.HandleUserInput(ctx, approvalSession.ID, types.UserInput{Text: "hi"})
	require.Error(t, err, "a user message on a waiting_approval session is still refused")

	result, err := f.rt.EnqueueEvent(ctx, approvalSession.ID, eventInput("gh", "evt-8",
		"pull_request.review_comment.created", map[string]any{"number": 143}), false)
	require.NoError(t, err)
	require.True(t, result.Queued, "an event waits in the mailbox instead of being refused")
}

// Consumption is skipped for an event nobody subscribed to, and a claimed event
// whose delivery is redelivered after a crash is run rather than answered as a
// duplicate: the key is only written after the message was accepted.
func TestEventConsumedOnlyAfterAcceptance(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	in := eventInput("gh", "evt-9", "pull_request.review_comment.created", map[string]any{"number": 143})

	// A session that cannot be loaded fails before anything is recorded.
	_, err := f.rt.EnqueueEvent(ctx, "fs-missing", in, false)
	require.Error(t, err)
	require.Equal(t, 0, f.consumedCount(t), "a failed delivery must not consume the key")

	// The same event is still runnable once the session is there.
	result, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.False(t, result.Duplicate)
	require.Equal(t, 1, f.consumedCount(t))
}

// The event idempotency log round-trips through the workspace file and keeps its
// rows across a fresh store instance.
func TestFileEventDedupeRoundTrip(t *testing.T) {
	store := storage.NewFileStore(quietTempDir(t))
	ctx := context.Background()

	first := NewFileEventDedupe(store)
	seen, err := first.Seen(ctx, "gh", "evt-10")
	require.NoError(t, err)
	require.False(t, seen)

	require.NoError(t, first.Mark(ctx, "gh", "evt-10", "fs-1", "ft-1"))
	seen, err = first.Seen(ctx, "gh", "evt-10")
	require.NoError(t, err)
	require.True(t, seen)

	reloaded := NewFileEventDedupe(store)
	seen, err = reloaded.Seen(ctx, "gh", "evt-10")
	require.NoError(t, err)
	require.True(t, seen, "the consumed key survives a new store over the same workspace")
	seen, err = reloaded.Seen(ctx, "ci", "evt-10")
	require.NoError(t, err)
	require.False(t, seen, "the key is (source, event_id), not event_id alone")

	data, err := store.Read(consumedEventsPath)
	require.NoError(t, err)
	var row map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(string(data))), &row))
	require.Equal(t, "gh", row["source"])
	require.Equal(t, "evt-10", row["event_id"])
}

// The three event roots stay where the session events live.
func TestEventOriginsAreExternal(t *testing.T) {
	require.True(t, isExternalOrigin(turnOriginEvent))
	require.True(t, isExternalOrigin(turnOriginSchedule))
	require.False(t, isExternalOrigin(turnOriginUser))
	require.False(t, isExternalOrigin(""))
	require.Contains(t, turnOriginText(turnOriginEvent), "silent")
	require.Contains(t, turnOriginText(turnOriginSchedule), "silent")
}

// A queued event message carries its origin, trigger and dispatch values so the
// drain can start the same turn a direct delivery would have.
func TestEnqueueUserInputStoresEventPayload(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	in := eventInput("gh", "evt-11", "pull_request.review_comment.created", map[string]any{"number": 143})
	in.Team = "default"
	in.DispatchParams = map[string]string{"number": "143"}

	msg, _, err := f.rt.enqueueUserInput(ctx, f.session, in)
	require.NoError(t, err)
	require.Equal(t, mailboxKindEvent, msg.Kind)
	require.Equal(t, "event", msg.Payload["origin"])
	stored := triggerOf(msg.Payload)
	require.NotNil(t, stored)
	require.Equal(t, "evt-11", stored.EventID)
	require.Equal(t, map[string]string{"number": "143"}, dispatchParamsOf(msg.Payload))

	// The file path the consumed log uses is the workspace-relative one.
	require.Equal(t, filepath.Join(".agents", "data", "events", "consumed.jsonl"), consumedEventsPath)
}

// AC-6/AC-7: the dispatch mapping resolves mapped paths and leaves out a path
// the event does not carry, so the command call fails naming the missing
// dispatch param instead of running with an empty argument.
func TestResolveEventDispatchOmitsUnresolvedFields(t *testing.T) {
	trigger := &types.TriggerInfo{
		Kind: "event", Source: "gh", EventID: "evt-6", Type: "pull_request.review_comment.created",
		Payload: map[string]any{"number": 143, "repo": "janostudio/heron-ai"},
	}
	got := resolveEventDispatch(map[string]string{
		"number":   "payload.number",
		"repo":     "payload.repo",
		"comment":  "payload.comment",
		"event_id": "trigger.event_id",
	}, trigger)
	require.Equal(t, map[string]string{
		"number":   "143",
		"repo":     "janostudio/heron-ai",
		"event_id": "evt-6",
	}, got)
	_, hasComment := got["comment"]
	require.False(t, hasComment, "an unresolved field must stay missing so the command fails on it")
}

// The filter and the type pattern are the matching rules: source exact, type
// exact or trailing-star prefix, filter one field equality.
func TestEventMatchAndFilter(t *testing.T) {
	sub := types.FlowEventSub{
		ID:     "pr-review",
		On:     types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
		Filter: "payload.number == 143",
	}
	trigger := &types.TriggerInfo{
		Kind: "event", Source: "gh", Type: "pull_request.review_comment.created",
		Payload: map[string]any{"number": 143},
	}
	require.True(t, eventMatches(sub, trigger))
	require.True(t, eventFilterMatches(sub.Filter, trigger))

	trigger.Type = "pull_request.edited"
	require.False(t, eventMatches(sub, trigger))

	trigger.Type = "pull_request.review_comment.created"
	trigger.Source = "ci"
	require.False(t, eventMatches(sub, trigger))

	trigger.Source = "gh"
	trigger.Payload = map[string]any{"number": 200}
	require.False(t, eventFilterMatches(sub.Filter, trigger))
	require.False(t, eventFilterMatches("payload.number > 143", trigger), "only equality is supported")
}

// AC-3 across Teams: while any user message is still waiting, an event for a
// free Team must not start ahead of it. The event waits its turn for the
// session, not only for its own Team.
func TestEventWaitsBehindUserOnAnotherTeam(t *testing.T) {
	defs := eventDefinitions()
	defs.Flow.Teams["reviewer"] = types.FlowTeamBinding{
		ID: "reviewer", TeamID: "reviewer-team", Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["reviewer-team"] = types.Team{ID: "reviewer-team"}
	defs.Flow.Events = []types.FlowEventSub{{
		ID:   "ci-failed",
		On:   types.EventMatch{Source: "ci", Type: "pipeline.failed"},
		Team: "reviewer",
	}}
	// The drain starts its turn in a goroutine: a quiet directory keeps the
	// temp cleanup from racing the writes that turn still makes.
	store := storage.NewFileStore(quietTempDir(t))
	rec := &eventTurnRecorder{}
	rt := newTestRuntime(defs, rec, storage.NewJSONLSessionWriter(store), nil)
	rt.SetEventDedupe(NewFileEventDedupe(store))
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-event-cross", types.SessionIdle)

	// Both messages are queued while a live turn holds the session: a person's
	// message for the entry Team, and an event for the free reviewer Team.
	_, clear := rt.markTurnRunning(ctx, session.ID)
	defer clear()
	_, err := rt.queueUserInput(ctx, session, types.UserInput{Text: "desk question", Team: "default"})
	require.NoError(t, err)
	eventIn := eventInput("ci", "evt-cross", "pipeline.failed", nil)
	queued, err := rt.EnqueueEvent(ctx, session.ID, eventIn, false)
	require.NoError(t, err)
	require.True(t, queued.Queued)

	clear()
	// The entry Team is busy, so the person's message cannot run yet; the
	// reviewer Team is free, so the old queue would run the event on it now.
	require.True(t, rt.tryMarkTeamBusy(session.ID, "default"))
	defer rt.clearTeamBusy(session.ID, "default")

	rt.drainQueuedInput(ctx, session.ID)
	require.Empty(t, rec.recorded(),
		"no turn may start while a user message is pending, even on a free Team")

	// The entry Team frees up: the person's message runs, and only then the event.
	rt.clearTeamBusy(session.ID, "default")
	rt.drainQueuedInput(ctx, session.ID)
	require.Eventually(t, func() bool {
		return len(rec.recorded()) == 2
	}, 5*time.Second, 10*time.Millisecond, "both queued messages run once the block clears")

	// The two turns run in their own goroutines once unblocked, so the record
	// of who was served first is the claim order in the event stream.
	events, replayErr := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, replayErr)
	claimed := []string{}
	for _, event := range events {
		if event.Type != types.EventMailboxMessageClaimed {
			continue
		}
		msg, _ := event.Payload["message"].(map[string]any)
		claimed = append(claimed, msg["kind"].(string))
	}
	require.Equal(t, []string{mailboxKindUser, mailboxKindEvent}, claimed, "user claimed before the event")
	// Let both drained turns finish their bookkeeping before the directory goes.
	require.Eventually(t, func() bool {
		box, loadErr := rt.loadMailbox(ctx, session.ID)
		if loadErr != nil || len(box) == 0 {
			return false
		}
		for _, msg := range box {
			if msg.Status != types.MailboxDelivered {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "both queued messages are delivered")
}

// AC-3's delivered event: a queued message that was served records
// session.mailbox.message.delivered exactly once, after the turn it ran.
func TestQueuedInputDeliversAfterItsTurn(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	_, clear := f.rt.markTurnRunning(ctx, f.session.ID)
	defer clear()
	_, err := f.rt.queueUserInput(ctx, f.session, types.UserInput{Text: "person first"})
	require.NoError(t, err)
	in := eventInput("gh", "evt-deliver", "pull_request.review_comment.created", map[string]any{"number": 143})
	queued, err := f.rt.EnqueueEvent(ctx, f.session.ID, in, false)
	require.NoError(t, err)
	require.True(t, queued.Queued)

	clear()
	f.rt.drainQueuedInput(ctx, f.session.ID)
	require.Eventually(t, func() bool {
		return len(f.eventsOfType(t, types.EventMailboxMessageDelivered)) == 2
	}, 5*time.Second, 10*time.Millisecond, "each served message writes one delivered event")

	require.Eventually(t, func() bool {
		box, loadErr := f.rt.loadMailbox(ctx, f.session.ID)
		if loadErr != nil || len(box) == 0 {
			return false
		}
		for _, msg := range box {
			if msg.Status != types.MailboxDelivered {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "both messages end delivered")
}

// The fallback text an event hands a Team when the caller supplied none names
// the event once: source, type, id, without repeating the type in the prefix.
func TestEventTextFallbackNamesTheEventOnce(t *testing.T) {
	trigger := &types.TriggerInfo{
		Kind: "event", Source: "ci", EventID: "evt-7", Type: "pipeline.failed",
	}
	got := eventText(types.UserInput{}, trigger)
	require.Equal(t, "event pipeline.failed (source=ci, id=evt-7)", got)
	require.Equal(t, 1, strings.Count(got, "pipeline.failed"), "the type appears once")

	require.Equal(t, "hello", eventText(types.UserInput{Text: "hello"}, trigger),
		"a caller-supplied text is used as-is")
	require.Equal(t, "", eventText(types.UserInput{Text: "  "}, nil),
		"no trigger and no text means no text")
	require.Equal(t, "event unspecified (source=ci, id=evt-8)",
		eventText(types.UserInput{}, &types.TriggerInfo{Source: "ci", EventID: "evt-8"}),
		"an event without a type still reads sensibly")
}

// A matched subscription whose turn was refused at entry leaves a skipped
// trace, so a delivery that ran nobody is explainable from the stream.
func TestEnqueueEventRecordsSkippedWhenTurnCannotStart(t *testing.T) {
	defs := eventDefinitions()
	// "verify" depends on "default", whose declared output record nothing has
	// published in this session: the turn is refused at entry.
	defs.Flow.Teams["verify"] = types.FlowTeamBinding{
		ID: "verify", TeamID: "verify-team", DependsOn: []string{"default"},
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["default-team"] = types.Team{ID: "default-team", Output: types.OutputSpec{Record: "Plan"}}
	defs.Flow.Events = []types.FlowEventSub{{
		ID:   "needs-plan",
		On:   types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
		Team: "verify",
	}}
	store := storage.NewFileStore(quietTempDir(t))
	rec := &eventTurnRecorder{}
	rt := newTestRuntime(defs, rec, storage.NewJSONLSessionWriter(store), nil)
	rt.SetEventDedupe(NewFileEventDedupe(store))
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-event-skip", types.SessionIdle)

	_, err := rt.EnqueueEvent(ctx, session.ID, eventInput("gh", "evt-skip",
		"pull_request.review_comment.created", map[string]any{"number": 143}), false)
	require.Error(t, err, "the dependency gate refuses the turn")
	require.Empty(t, rec.recorded())

	events, replayErr := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, replayErr)
	skipped := 0
	for _, event := range events {
		if event.Type == types.EventEventSkipped {
			skipped++
			require.Equal(t, "verify", event.Payload["team"])
			require.NotEmpty(t, event.Payload["reason"])
		}
	}
	require.Equal(t, 1, skipped, "a refused matched event leaves one skipped trace")
}

// Numbers in an event payload must keep their decimal literal: decoding a body
// without UseNumber turns 1234567890 into 1.23456789e+09, and a filter or a
// dispatch value written as the decimal would never match.
func TestEventFieldStringKeepsDecimalNumbers(t *testing.T) {
	require.Equal(t, "1234567890", eventFieldString(json.Number("1234567890")))
	require.Equal(t, "1234567890", eventFieldString(float64(1234567890)),
		"a float64 from a mailbox round trip is printed without an exponent")
	require.Equal(t, "1000000", eventFieldString(json.Number("1000000")))
	require.Equal(t, "plain", eventFieldString("plain"))

	trigger := &types.TriggerInfo{
		Kind: "event", Source: "gh", EventID: "evt-num", Type: "t",
		Payload: map[string]any{"number": json.Number("1000000"), "id": json.Number("1234567890")},
	}
	require.True(t, eventFilterMatches("payload.number == 1000000", trigger),
		"a number filter must match its decimal literal")
	require.False(t, eventFilterMatches("payload.number == 1e+06", trigger))
	require.Equal(t, map[string]string{"id": "1234567890"},
		resolveEventDispatch(map[string]string{"id": "payload.id"}, trigger))
}

// The mailbox stores a payload as JSON, so a trigger that comes back through it
// has float64 numbers. The queued path must still produce decimal dispatch and
// filter values.
func TestEventNumberSurvivesMailboxRoundTrip(t *testing.T) {
	stored := map[string]any{"trigger": &types.TriggerInfo{
		Kind: "event", Source: "gh", EventID: "evt-num-q", Type: "pull_request.review_comment.created",
		Payload: map[string]any{"number": json.Number("1000000"), "id": json.Number("1234567890")},
	}}
	// One JSON round trip is what enqueue → load does.
	encoded, err := json.Marshal(stored)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))

	trigger := triggerOf(decoded)
	require.NotNil(t, trigger)
	require.True(t, eventFilterMatches("payload.number == 1000000", trigger),
		"a queued event must pass the same filter")
	require.Equal(t, map[string]string{"id": "1234567890"},
		resolveEventDispatch(map[string]string{"id": "payload.id"}, trigger))
}

// Two matched subscriptions: when the first is refused at entry, the second
// still runs; the skipped trace names the refused team and the key is consumed
// because something actually started.
func TestEnqueueEventPartialFailureKeepsGoing(t *testing.T) {
	defs := eventDefinitions()
	defs.Flow.Teams["verify"] = types.FlowTeamBinding{
		ID: "verify", TeamID: "verify-team", DependsOn: []string{"default"},
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["default-team"] = types.Team{
		ID:     "default-team",
		Calls:  map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
		Output: types.OutputSpec{From: "answer", Record: "Plan"},
	}
	defs.Agents = map[string]types.AgentConfig{"answer-only": {Name: "answer-only"}}
	defs.Flow.Events = []types.FlowEventSub{
		{
			ID:   "needs-plan",
			On:   types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
			Team: "verify",
		},
		{
			ID:   "pr-review",
			On:   types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
			Team: "default",
		},
	}
	store := storage.NewFileStore(quietTempDir(t))
	rec := &eventTurnRecorder{}
	rt := newTestRuntime(defs, rec, storage.NewJSONLSessionWriter(store), nil)
	rt.SetEventDedupe(NewFileEventDedupe(store))
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-event-partial", types.SessionIdle)

	in := eventInput("gh", "evt-partial", "pull_request.review_comment.created", map[string]any{"number": 143})
	_, err := rt.EnqueueEvent(ctx, session.ID, in, false)
	require.Error(t, err, "the refused subscription's error is still reported")
	require.Len(t, rec.recorded(), 1, "the other subscription still ran")

	events, replayErr := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, replayErr)
	skipped := 0
	for _, event := range events {
		if event.Type == types.EventEventSkipped {
			skipped++
			require.Equal(t, "verify", event.Payload["team"])
		}
	}
	require.Equal(t, 1, skipped)

	// Something started, so the key was consumed: a redelivery is a duplicate.
	again, err := rt.EnqueueEvent(ctx, session.ID, in, false)
	require.NoError(t, err)
	require.True(t, again.Duplicate)
	require.Len(t, rec.recorded(), 1, "a duplicate must not run the surviving subscription twice")
}

// When every matched subscription is refused, the delivery ran nobody: the key
// must stay unclaimed so the provider's redelivery gets another chance instead
// of being answered as a duplicate nobody ever executed.
func TestEnqueueEventAllRefusedDoesNotConsumeKey(t *testing.T) {
	defs := eventDefinitions()
	defs.Flow.Teams["verify"] = types.FlowTeamBinding{
		ID: "verify", TeamID: "verify-team", DependsOn: []string{"default"},
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["default-team"] = types.Team{
		ID:     "default-team",
		Calls:  map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
		Output: types.OutputSpec{From: "answer", Record: "Plan"},
	}
	defs.Teams["verify-team"] = types.Team{
		ID:    "verify-team",
		Calls: map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
	}
	defs.Agents = map[string]types.AgentConfig{"answer-only": {Name: "answer-only"}}
	defs.Flow.Events = []types.FlowEventSub{{
		ID:   "needs-plan",
		On:   types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
		Team: "verify",
	}}
	store := storage.NewFileStore(quietTempDir(t))
	rec := &eventTurnRecorder{}
	rt := newTestRuntime(defs, rec, storage.NewJSONLSessionWriter(store), nil)
	rt.SetEventDedupe(NewFileEventDedupe(store))
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-event-allrefused", types.SessionIdle)

	in := eventInput("gh", "evt-refused", "pull_request.review_comment.created", map[string]any{"number": 143})
	_, err := rt.EnqueueEvent(ctx, session.ID, in, false)
	require.Error(t, err)
	require.Empty(t, rec.recorded())

	// Nothing was consumed: the next delivery is not a duplicate.
	seen, seenErr := NewFileEventDedupe(store).Seen(ctx, "gh", "evt-refused")
	require.NoError(t, seenErr)
	require.False(t, seen, "an all-refused delivery must not claim the idempotency key")

	// A redelivery is not short-circuited as a duplicate: it is attempted again
	// and reports the same refusal, because the event was never consumed.
	again, retryErr := rt.EnqueueEvent(ctx, session.ID, in, false)
	require.Error(t, retryErr)
	require.False(t, again.Duplicate, "a retry of an all-refused delivery must not be answered as a duplicate")
	require.Empty(t, rec.recorded())

}

// consume compaction: rows past the 7-day window are removed from the file on
// the first load, so the log does not grow forever.
func TestFileEventDedupeCompactsExpiredOnLoad(t *testing.T) {
	store := storage.NewFileStore(quietTempDir(t))
	now := time.Now().UTC()
	expired := consumedEvent{Source: "old", EventID: "e-old", At: now.Add(-8 * 24 * time.Hour)}
	fresh := consumedEvent{Source: "new", EventID: "e-new", At: now}
	data, err := json.Marshal(expired)
	require.NoError(t, err)
	data = append(data, '\n')
	second, err := json.Marshal(fresh)
	require.NoError(t, err)
	data = append(data, second...)
	data = append(data, '\n')
	require.NoError(t, store.Append(consumedEventsPath, data))

	dedupe := NewFileEventDedupe(store)
	seen, err := dedupe.Seen(context.Background(), "old", "e-old")
	require.NoError(t, err)
	require.False(t, seen, "an expired row is not a consumed event")

	kept, err := store.Read(consumedEventsPath)
	require.NoError(t, err)
	lines := []string{}
	for _, line := range strings.Split(string(kept), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	require.Len(t, lines, 1, "the expired row is dropped from the file")
	require.Contains(t, lines[0], "e-new")

	seen, err = dedupe.Seen(context.Background(), "new", "e-new")
	require.NoError(t, err)
	require.True(t, seen)
}

// EventWouldFire is the session-free match check a transport asks before
// opening a session: a subscription's source/type/filter decide it, and a
// delivery that matches nothing is counted as received and filtered.
func TestEventWouldFireMatchesSubscriptions(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()

	hit := &types.TriggerInfo{
		Kind: "event", Source: "gh", EventID: "evt-fire", Type: "pull_request.review_comment.created",
		Payload: map[string]any{"number": 143},
	}
	fire, err := f.rt.EventWouldFire(ctx, hit)
	require.NoError(t, err)
	require.True(t, fire, "a matching subscription fires")

	filtered := &types.TriggerInfo{
		Kind: "event", Source: "gh", EventID: "evt-filtered", Type: "pull_request.review_comment.created",
		Payload: map[string]any{"number": 200},
	}
	fire, err = f.rt.EventWouldFire(ctx, filtered)
	require.NoError(t, err)
	require.False(t, fire, "a failing filter does not fire")

	unmatched := &types.TriggerInfo{
		Kind: "event", Source: "ci", EventID: "evt-nomatch", Type: "pipeline.failed",
	}
	fire, err = f.rt.EventWouldFire(ctx, unmatched)
	require.NoError(t, err)
	require.False(t, fire, "an event no subscription names does not fire")

	events, replayErr := f.rt.replayFlowEvents(ctx, f.session.ID)
	require.NoError(t, replayErr)
	for _, event := range events {
		require.False(t, strings.HasPrefix(event.Type, "session.event."),
			"the match check has no session to write to: %s", event.Type)
	}

	fire, err = f.rt.EventWouldFire(ctx, nil)
	require.NoError(t, err)
	require.False(t, fire)
}
