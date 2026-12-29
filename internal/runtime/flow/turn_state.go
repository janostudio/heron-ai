package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// replyPayloadField is what a turn publishes as its text.
//
// A turn that is still waiting for a Team has no answer yet: its text is a
// progress line ("已转给执行侧…"). Publishing it invites every client to render
// it as the reply, and a client that does so twice — as s19 did — leaves the
// user with two identical progress lines and no conclusion. The intermediate
// flag alone is not enough: it only works if the client reads it.
//
// So an intermediate turn publishes no reply at all. The conclusion arrives on
// the turn that actually has one.
func replyPayloadField(reply string, intermediate bool) string {
	if intermediate {
		return ""
	}
	return reply
}

// HasPendingTeamWork reports whether a Team dispatched from this session is
// still running. Transports use it while following async turns: flow.jsonl
// records a dispatched Team only when it answers, so without this a follower
// sees an empty stream during the whole hand-over and closes early.
func (r *Runtime) HasPendingTeamWork(ctx context.Context, sessionID string) bool {
	return r.hasPendingTeamCall(ctx, sessionID)
}

// hasPendingTeamWork reports whether any pending Team task is still out.
// SessionBusy is the single answer for "is anything executing for this
// session": a live flow turn, a background Team round, detached session work,
// or a queued/running durable Tool task (an async TeamRun included). Status,
// recovery, record and the session list all read it instead of folding their
// own version from events.
func (r *Runtime) SessionBusy(ctx context.Context, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	if r.sessionTurnRunning(sessionID) {
		return true
	}
	if len(r.liveTeamsFor(sessionID)) > 0 {
		return true
	}
	if r.hasLiveSessionWork(sessionID) {
		return true
	}
	return r.hasPendingToolTask(ctx, sessionID)
}

// BusySessions answers SessionBusy for many sessions at once. The durable
// task store is read once for the whole set: SessionBusy reads it per call,
// which makes a list of N sessions cost N scans of the task directory.
func (r *Runtime) BusySessions(ctx context.Context, sessionIDs []string) map[string]bool {
	return r.busySessionsWith(ctx, sessionIDs, nil)
}

// busySessionsWith is BusySessions over a task snapshot the caller already read.
// A nil snapshot reads the durable task store once here, which is what
// BusySessions does; the batch recovery fold passes its own snapshot so the
// list and the recovery answer share one pass.
func (r *Runtime) busySessionsWith(ctx context.Context, sessionIDs []string, tasks *toolTaskSnapshot) map[string]bool {
	out := make(map[string]bool, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return out
	}
	pending := r.pendingToolTaskSessions(ctx, tasks)
	for _, sessionID := range sessionIDs {
		if sessionID == "" {
			continue
		}
		if r.sessionTurnRunning(sessionID) || len(r.liveTeamsFor(sessionID)) > 0 ||
			r.hasLiveSessionWork(sessionID) || pending[sessionID] {
			out[sessionID] = true
		}
	}
	return out
}

// pendingToolTaskSessions is the session set of every queued or running Tool
// task, read from the store once.
func (r *Runtime) pendingToolTaskSessions(ctx context.Context, snapshot *toolTaskSnapshot) map[string]bool {
	out := make(map[string]bool)
	tasks := []types.ToolTask(nil)
	if snapshot != nil && snapshot.loaded {
		tasks = snapshot.tasks
	} else {
		if r.tasks == nil {
			return out
		}
		listed, err := r.tasks.List(ctx)
		if err != nil {
			return out
		}
		tasks = listed
	}
	for _, task := range tasks {
		if task.FlowSessionID == "" {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			out[task.FlowSessionID] = true
		}
	}
	return out
}

func (r *Runtime) hasLiveSessionWork(sessionID string) bool {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	return len(r.sessionWork[sessionID]) > 0
}

// hasPendingTeamCall reports whether this session still has a Team call running.
// It is the only signal that tells "this turn answered the user" apart from
// "this turn handed work over and is waiting", and only the engine has it.
func (r *Runtime) hasPendingTeamCall(ctx context.Context, sessionID string) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			return true
		}
	}
	return false
}

// hasPendingToolTask reports whether any durable Tool task of this session is
// still out. A session with one is waiting_tool even when a parallel turn ends
// normally.
func (r *Runtime) hasPendingToolTask(ctx context.Context, sessionID string) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			return true
		}
	}
	return false
}

// hasPendingTeamCallFor reports whether a Team call THIS turn dispatched is
// still out. Scoping by caller Team is not enough with several turns live in
// one session: the entry Team runs every turn, so a call it dispatched in an
// earlier turn looks like this turn's pending work and erased an answer that
// was already complete. The Team turn that dispatched a call is recorded on
// the task as agent_turn_id ("<team turn id>:<call>"), which is what decides
// whether the call belongs to this turn.
func (r *Runtime) hasPendingTeamCallFor(ctx context.Context, sessionID string, results []types.TeamTurnResult) bool {
	if r.tasks == nil || sessionID == "" {
		return false
	}
	teams := make(map[string]bool, len(results))
	turns := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Turn.TeamID != "" {
			teams[result.Turn.TeamID] = true
		}
		if result.Turn.ID != "" {
			turns[result.Turn.ID] = true
		}
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || task.ToolName != types.ToolNameTeamRun {
			continue
		}
		if task.Status != types.ToolTaskQueued && task.Status != types.ToolTaskRunning {
			continue
		}
		if agentTurn, _ := task.Arguments["agent_turn_id"].(string); agentTurn != "" && len(turns) > 0 {
			if !dispatchedByTurn(agentTurn, turns) {
				continue
			}
			return true
		}
		if len(teams) > 0 {
			if caller, _ := task.Arguments["caller_team"].(string); caller != "" && !teams[caller] {
				continue
			}
		}
		return true
	}
	return false
}

// dispatchedByTurn reports whether a task's agent_turn_id ("<turn>:<call>")
// belongs to one of the given Team turns.
func dispatchedByTurn(agentTurnID string, turns map[string]bool) bool {
	for turnID := range turns {
		if agentTurnID == turnID || strings.HasPrefix(agentTurnID, turnID+":") {
			return true
		}
	}
	return false
}

// markTurnRunning records that this process is executing a turn for a session.
// closeInterruptedTurns gives every execution left running a terminal event
// before this process starts a new turn on the session.
//
// A process that exits mid-turn leaves started events with no terminal: a
// replay of 128 real sessions found 13 such FlowTurns and 22 TeamTurns, all on
// the tail of a session. Without a terminal the state reads "still running"
// forever, so every consumer asking "is it done" has to infer it — and an
// inferred state is exactly what produces duplicated or missing output.
//
// Only the FlowTurn is closed here. Team and call turns belong to it: a client
// reading the flow level sees the session become resumable again, and the
// deeper records stay as they were for anyone debugging from the event stream.
func (r *Runtime) closeInterruptedTurns(ctx context.Context, sessionID string) {
	if r == nil || r.sessions == nil || sessionID == "" {
		return
	}
	r.turnMu.Lock()
	if r.closedInterrupts == nil {
		r.closedInterrupts = make(map[string]bool)
	}
	alreadyClosed := r.closedInterrupts[sessionID]
	r.closedInterrupts[sessionID] = true
	r.turnMu.Unlock()
	if alreadyClosed {
		return
	}
	replay, err := r.sessions.Replay(ctx, sessionID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	for _, item := range interruptedExecutions(replay.Events, r.liveIndexFor(sessionID)) {
		if item.Kind != "flow_turn" || item.FlowTurnID == "" {
			continue
		}
		turn := types.FlowTurn{
			ID:            item.FlowTurnID,
			FlowSessionID: sessionID,
			Attempt:       item.Attempt,
			RecoveryOf:    item.RecoveryOf,
			Input:         item.Input,
			StopReason:    types.StopCancelled,
			StartedAt:     item.StartedAt,
			FinishedAt:    &now,
		}
		if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventFlowTurnEnded,
				FlowSessionID: sessionID,
				FlowTurnID:    item.FlowTurnID,
				Attempt:       item.Attempt,
				RecoveryOf:    item.RecoveryOf,
			},
			Payload: map[string]any{
				"turn":  turn,
				"error": "interrupted: the process stopped while this turn was running",
				// intermediate keeps a truncated progress turn from being
				// relayed as an answer now that it has a terminal.
				"intermediate": true,
			},
		}); err != nil {
			logging.Warn("close interrupted turn failed", map[string]any{
				"flow_session_id": sessionID,
				"flow_turn_id":    item.FlowTurnID,
				"error":           err.Error(),
			})
		}
	}
}

// markTurnRunning publishes the turn as live and returns a context Cancel can
// cancel, plus the cleanup that unpublishes it.
//
// The empty Team is the "a turn is running but its starting Team is unknown"
// form: it keeps every Team busy, which is what callers that only know a turn
// is in flight need.
func (r *Runtime) markTurnRunning(ctx context.Context, sessionID string) (context.Context, func()) {
	return r.markTurnRunningFor(ctx, sessionID, "", "")
}

// markTurnRunningFor publishes a turn as live under the Team it started at.
// Two turns with different starting Teams may be live in one session at the
// same time; the same Team still runs one turn at a time. origin is this
// turn's own origin, carried to the steering inbox so only a user-answer turn
// accepts mid-flight messages.
func (r *Runtime) markTurnRunningFor(ctx context.Context, sessionID, teamID, origin string) (context.Context, func()) {
	if sessionID == "" {
		return ctx, func() {}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	r.turnMu.Lock()
	if r.runningTurns == nil {
		r.runningTurns = make(map[string]map[string]int)
	}
	if r.runningTurns[sessionID] == nil {
		r.runningTurns[sessionID] = make(map[string]int)
	}
	if r.turnCancels == nil {
		r.turnCancels = make(map[string]map[int]context.CancelFunc)
	}
	if r.turnCancels[sessionID] == nil {
		r.turnCancels[sessionID] = make(map[int]context.CancelFunc)
	}
	r.runningTurns[sessionID][teamID]++
	r.nextTurnID++
	turnID := r.nextTurnID
	r.turnCancels[sessionID][turnID] = cancel
	r.turnMu.Unlock()
	// The inbox is published for exactly as long as this turn runs: a message
	// arriving inside that window is taken by the turn, and one arriving after
	// it falls back to the queue-and-drain path.
	clearInbox := r.registerSteeringInbox(sessionID, teamID, origin)
	return turnCtx, func() {
		cancel()
		clearInbox()
		r.turnMu.Lock()
		if teams := r.runningTurns[sessionID]; teams != nil {
			teams[teamID]--
			if teams[teamID] <= 0 {
				delete(teams, teamID)
			}
			if len(teams) == 0 {
				delete(r.runningTurns, sessionID)
			}
		}
		if cancels := r.turnCancels[sessionID]; cancels != nil {
			delete(cancels, turnID)
			if len(cancels) == 0 {
				delete(r.turnCancels, sessionID)
			}
		}
		r.turnMu.Unlock()
	}
}

// sessionTurnRunning reports whether this process is running a turn for the
// session right now. Recovery reads it: "started, no completion" means
// interrupted only when nobody here is running it.
func (r *Runtime) sessionTurnRunning(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0
}

// cancelRunningTurn stops every turn this process is running for the session.
// Reporting "cancelled" without this leaves the in-flight model call and its
// answer to arrive afterwards.
func (r *Runtime) cancelRunningTurn(sessionID string) bool {
	r.turnMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.turnCancels[sessionID]))
	for _, cancel := range r.turnCancels[sessionID] {
		cancels = append(cancels, cancel)
	}
	r.turnMu.Unlock()
	if len(cancels) == 0 {
		return false
	}
	for _, cancel := range cancels {
		cancel()
	}
	return true
}

// isTurnRunning reports whether this process has a live turn for the session.
func (r *Runtime) isTurnRunning(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0
}

// anyTurnBusy reports whether this process has a live or claimed turn for the
// session, whatever Team it belongs to.
func (r *Runtime) anyTurnBusy(sessionID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return len(r.runningTurns[sessionID]) > 0 || len(r.reservedTurns[sessionID]) > 0
}

// teamTurnRunning reports whether this process has a live turn for the session
// that owns teamID. A turn with an unknown starting Team counts for every Team.
func (r *Runtime) teamTurnRunning(sessionID, teamID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	teams := r.runningTurns[sessionID]
	if len(teams) == 0 {
		return false
	}
	if teams[""] > 0 {
		return true
	}
	return teams[teamID] > 0
}

// teamTurnBusy reports whether teamID in this session has a turn running or
// claimed and about to run. A queued message for the Team has to wait for it.
func (r *Runtime) teamTurnBusy(sessionID, teamID string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if reserved := r.reservedTurns[sessionID]; len(reserved) > 0 {
		if reserved[""] > 0 || reserved[teamID] > 0 {
			return true
		}
	}
	teams := r.runningTurns[sessionID]
	if len(teams) == 0 {
		return false
	}
	if teams[""] > 0 {
		return true
	}
	return teams[teamID] > 0
}

// instanceTurnReservationKey names one isolated instance's reservation. The
// separator cannot appear in a binding name, so an instance reservation never
// collides with the Team-wide reservation a shared turn takes; the task_key is
// the identity, because a brand-new instance has no ordinal until it runs.
func instanceTurnReservationKey(teamID, taskKey string) string {
	return fmt.Sprintf("%s\x00%s", teamID, taskKey)
}

// reserveTeamTurn claims a Team's slot for a queued turn the drain is about to
// start, closing the window before the turn registers itself as live.
func (r *Runtime) reserveTeamTurn(sessionID, teamID string) {
	r.reserveTurn(sessionID, teamID)
}

// releaseTeamTurn releases the reservation taken by reserveTeamTurn.
func (r *Runtime) releaseTeamTurn(sessionID, teamID string) {
	r.releaseTurn(sessionID, teamID)
}

// reserveInstanceTurn is reserveTeamTurn for one isolated instance: the drain
// holds the slot the turn is about to take, and only the messages for that
// instance have to wait for it.
func (r *Runtime) reserveInstanceTurn(sessionID, teamID, taskKey string) {
	r.reserveTurn(sessionID, instanceTurnReservationKey(teamID, taskKey))
}

// releaseInstanceTurn releases the reservation taken by reserveInstanceTurn.
func (r *Runtime) releaseInstanceTurn(sessionID, teamID, taskKey string) {
	r.releaseTurn(sessionID, instanceTurnReservationKey(teamID, taskKey))
}

// instanceTurnReserved reports whether a drained turn was claimed for this
// instance and has not registered itself live yet.
func (r *Runtime) instanceTurnReserved(sessionID, teamID, taskKey string) bool {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	return r.reservedTurns[sessionID][instanceTurnReservationKey(teamID, taskKey)] > 0
}

func (r *Runtime) reserveTurn(sessionID, key string) {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if r.reservedTurns == nil {
		r.reservedTurns = make(map[string]map[string]int)
	}
	if r.reservedTurns[sessionID] == nil {
		r.reservedTurns[sessionID] = make(map[string]int)
	}
	r.reservedTurns[sessionID][key]++
}

func (r *Runtime) releaseTurn(sessionID, key string) {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	slots := r.reservedTurns[sessionID]
	if slots == nil {
		return
	}
	slots[key]--
	if slots[key] <= 0 {
		delete(slots, key)
	}
	if len(slots) == 0 {
		delete(r.reservedTurns, sessionID)
	}
}

// liveTurnCount counts the live turns of one session, including the caller's
// own turn when finishTurn asks whether somebody else is still running.
func (r *Runtime) liveTurnCount(sessionID string) int {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	total := 0
	for _, count := range r.runningTurns[sessionID] {
		total += count
	}
	return total
}

// registerSessionWork returns a cancellable context for work that must outlive
// the turn that started it, plus a release func to call when that work ends.
//
// The context is deliberately not derived from the caller's: a dispatched Team
// keeps running after the FlowTurn returns, so inheriting that context would
// kill it at once. Detaching it from the caller does not mean detaching it from
// the session, which is what this map restores.
func (r *Runtime) registerSessionWork(sessionID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancelMu.Lock()
	if r.sessionWork == nil {
		r.sessionWork = make(map[string]map[int]context.CancelFunc)
	}
	if r.sessionWork[sessionID] == nil {
		r.sessionWork[sessionID] = make(map[int]context.CancelFunc)
	}
	id := r.nextWorkID
	r.nextWorkID++
	r.sessionWork[sessionID][id] = cancel
	r.cancelMu.Unlock()

	return ctx, func() {
		cancel()
		r.cancelMu.Lock()
		if work := r.sessionWork[sessionID]; work != nil {
			delete(work, id)
			if len(work) == 0 {
				delete(r.sessionWork, sessionID)
			}
		}
		r.cancelMu.Unlock()
	}
}

// cancelSessionWork stops every background execution registered for a session
// and reports how many were running. The cancel funcs are removed before being
// called so a concurrent release cannot double-delete.
func (r *Runtime) cancelSessionWork(sessionID string) int {
	r.cancelMu.Lock()
	work := r.sessionWork[sessionID]
	delete(r.sessionWork, sessionID)
	r.cancelMu.Unlock()

	for _, cancel := range work {
		cancel()
	}
	return len(work)
}

// sessionStatusAfterTurn maps a turn outcome onto the session state. A failed
// turn ends that turn, not the conversation: the session goes back to
// waiting_input so the next user message starts a new turn, while the turn
// itself keeps the failed status and the error callers display. SessionFailed
// stays in the enum for old session data; nothing new writes it.
func sessionStatusAfterTurn(status types.SessionStatus) types.SessionStatus {
	if status == types.SessionFailed {
		return types.SessionIdle
	}
	return status
}

func joinReply(current, next string) string {
	if strings.TrimSpace(current) == "" {
		return next
	}
	if strings.TrimSpace(next) == "" {
		return current
	}
	return current + "\n\n" + next
}

// decodeValue fills target from a payload value that survived the JSONL round
// trip as map[string]any. It decodes raw JSON bytes straight into target and
// copies a value that already has the target's type: neither path re-encodes
// the payload, which for a multi-megabyte team_result is the dominant cost.
func decodeValue(value any, target any) error {
	if value == nil || target == nil {
		return nil
	}
	switch typed := value.(type) {
	case json.RawMessage:
		return json.Unmarshal(typed, target)
	}
	src := reflect.ValueOf(value)
	dst := reflect.ValueOf(target)
	// Only structs take the direct path: copying a map or slice would alias the
	// payload instead of decoding an independent copy.
	if dst.Kind() == reflect.Pointer && !dst.IsNil() &&
		dst.Elem().Kind() == reflect.Struct &&
		src.Type().AssignableTo(dst.Elem().Type()) {
		dst.Elem().Set(src)
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

// decodePayloadValue fills target from one payload entry. When the event
// carries the original JSON bytes for that entry (a replayed team_result),
// they are unmarshaled directly; otherwise the decoded map goes through
// decodeValue. This is the read path for the large entries: without it every
// read re-encodes the whole decoded tree just to decode it again.
func decodePayloadValue(event storage.SessionEvent, key string, target any) error {
	if raw, ok := event.RawPayload(key); ok {
		return json.Unmarshal(raw, target)
	}
	if event.Payload == nil {
		return nil
	}
	raw, ok := event.Payload[key]
	if !ok {
		return nil
	}
	return decodeValue(raw, target)
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func newID(prefix string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return prefix + "_" + hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

// recentActivationWindow is how many activations a tripped Team-turn backstop
// reports. Six is enough to show a two-Team cycle repeating without turning
// the error into a log dump.
const recentActivationWindow = 6

// activationPair names one edge of the activation graph, e.g. "owner→worktree".
// The entry Team has no activator, so it is labelled distinctly rather than
// showing up as "→entry".
func activationPair(act activation) string {
	if act.activator == "" {
		return "entry→" + act.teamID
	}
	return act.activator + "→" + act.teamID
}

// topActivationPairs returns the most frequent edges, most-used first.
func topActivationPairs(counts map[string]int) []string {
	type pair struct {
		name string
		n    int
	}
	pairs := make([]pair, 0, len(counts))
	for name, n := range counts {
		pairs = append(pairs, pair{name, n})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].n != pairs[j].n {
			return pairs[i].n > pairs[j].n
		}
		return pairs[i].name < pairs[j].name
	})
	if len(pairs) > 3 {
		pairs = pairs[:3]
	}
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, fmt.Sprintf("%s ×%d", p.name, p.n))
	}
	return out
}
