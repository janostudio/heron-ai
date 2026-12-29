package view

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/trace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type eventView struct {
	Seq           int64          `json:"seq"`
	Type          string         `json:"type"`
	FlowTurnID    string         `json:"flow_turn_id,omitempty"`
	TeamSessionID string         `json:"team_session_id,omitempty"`
	TeamTurnID    string         `json:"team_turn_id,omitempty"`
	CallTurnID    string         `json:"call_turn_id,omitempty"`
	TeamID        string         `json:"team_id,omitempty"`
	CallID        string         `json:"call_id,omitempty"`
	CallType      types.CallType `json:"call_type,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	Payload       map[string]any `json:"payload,omitempty"`
	Truncated     bool           `json:"truncated,omitempty"`
	// Omitted lists the payload fields left out of this projection. A client
	// that wants them asks again with fields=full or fields=blob. It is kept
	// apart from Truncated, which means the payload was cut for exceeding the
	// size cap and cannot be recovered by re-asking this endpoint.
	Omitted []string `json:"omitted,omitempty"`
}

// nodeView is one node of the execution tree.
type nodeView struct {
	ID            string         `json:"id"`
	Kind          string         `json:"kind"`
	Parent        string         `json:"parent,omitempty"`
	Children      []string       `json:"children,omitempty"`
	Status        string         `json:"status,omitempty"`
	FirstSeq      int64          `json:"first_seq"`
	LastSeq       int64          `json:"last_seq"`
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty"`
	Attempt       int            `json:"attempt,omitempty"`
	FlowTurnID    string         `json:"flow_turn_id,omitempty"`
	TeamSessionID string         `json:"team_session_id,omitempty"`
	TeamTurnID    string         `json:"team_turn_id,omitempty"`
	CallID        string         `json:"call_id,omitempty"`
	CallType      types.CallType `json:"call_type,omitempty"`
	AgentID       string         `json:"agent_id,omitempty"`
	TeamID        string         `json:"team_id,omitempty"`
	FlowSessionID string         `json:"flow_session_id,omitempty"`
	// Instance numbers the Team session when the Team runs isolated: the same
	// Team dispatched twice is two sessions, and the page has to name which one
	// a turn belongs to. Zero for a shared Team, which has one session.
	Instance int `json:"instance,omitempty"`
	// TaskKey groups the sessions that work on one task; DispatchCount says how
	// many times the instance ran, which is what a retry is.
	TaskKey          string `json:"task_key,omitempty"`
	Lifecycle        string `json:"lifecycle,omitempty"`
	DispatchCount    int    `json:"dispatch_count,omitempty"`
	DispatchedBy     string `json:"dispatched_by,omitempty"`
	DispatchedByCall string `json:"dispatched_by_call,omitempty"`
	// Origin and UserTurn describe a flow_turn node: a dispatch or resume turn is
	// an execution turn, not something the user asked for, and the tree labels
	// the two differently.
	Origin   string `json:"origin,omitempty"`
	UserTurn bool   `json:"user_turn,omitempty"`
}

// factsView is the KPI strip. Every number is derived, never stored, so it
// always agrees with the events below it.
type factsView struct {
	// Turns counts user turns only: one user message can leave several FlowTurns
	// behind (the dispatch to a downstream Team, the continuation after a tool
	// result), and those are reported separately as internal turns.
	Turns         int      `json:"turns"`
	InternalTurns int      `json:"internal_turns"`
	TeamTurns     int      `json:"team_turns"`
	Calls         int      `json:"calls"`
	ToolCalls     int      `json:"tool_calls"`
	ToolFailure   int      `json:"tool_failures"`
	Compactions   int      `json:"compactions"`
	Mailbox       int      `json:"mailbox_messages"`
	Models        []string `json:"models,omitempty"`
	InputTokens   int      `json:"input_tokens"`
	OutputTokens  int      `json:"output_tokens"`
	// CacheHitTokens is how much of InputTokens the provider served from its
	// prompt cache. It is the only direct evidence that the stable prefix is
	// being reused, so the page shows it rather than leaving it in the log.
	CacheHitTokens int `json:"cache_hit_tokens"`
	// CacheMissTokens is the part the provider had to read fresh. Zero when the
	// provider does not report misses; the page then falls back to InputTokens
	// as the denominator.
	CacheMissTokens int `json:"cache_miss_tokens"`
	// PromptCacheHitTokens and CacheReadInputTokens are the per-name totals
	// behind CacheHitTokens: the same hit count arrives under one name or the
	// other, so a consumer folding in more responses sums each name on its own
	// and takes the larger of the two totals.
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	CacheReadInputTokens int `json:"cache_read_input_tokens"`
	// CacheReported is true only when every contributing response reported a
	// cache counter. CacheHitRate is the Go-computed percentage (hit over
	// PromptTokens, clamped to 100) so the page prints the same number the CLI
	// does instead of deriving a second formula in script.
	CacheReported bool    `json:"cache_reported"`
	CacheHitRate  float64 `json:"cache_hit_rate"`
}

// maxPayloadBytes keeps one runaway tool output from turning the whole record
// into a multi-megabyte response. The page shows the cut honestly.
const maxPayloadBytes = 256 * 1024

// eventFieldMode is how much of each event's payload the record endpoints send.
//
// summary is the default: the large subtrees only a dedicated view reads are
// dropped and listed in omitted. full returns the payload as stored, up to the
// size cap. blob is the on-demand read: it skips both the summary projection
// and the size cap so the caller gets the payload body it asked for.
type eventFieldMode string

const (
	fieldsSummary eventFieldMode = "summary"
	fieldsFull    eventFieldMode = "full"
	fieldsBlob    eventFieldMode = "blob"
)

func eventFieldModeFrom(query url.Values) (eventFieldMode, error) {
	if query.Get("with_blob") == "1" {
		return fieldsBlob, nil
	}
	switch strings.TrimSpace(query.Get("fields")) {
	case "", string(fieldsSummary):
		return fieldsSummary, nil
	case string(fieldsFull):
		return fieldsFull, nil
	case string(fieldsBlob):
		return fieldsBlob, nil
	default:
		return fieldsSummary, fmt.Errorf("fields must be summary, full, or blob")
	}
}

// HandleRecord returns what the page needs for one session: the merged
// timeline, the derived counts, and the links the transcript groups by.
//
// The execution tree is not part of it: the tree view is its only reader and
// it is an order of magnitude larger than the timeline page, so it is fetched
// on its own (GET /api/sessions/{id}/nodes) when that view is opened.
// `?with_tree=1` includes it for a caller that wants both in one response.
func (h *Handler) HandleRecord(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if strings.TrimSpace(sessionID) == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if h.sessions == nil || h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	afterSeq, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	pageOptions, err := recordPageOptionsFrom(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pageOptions.AfterSeq = afterSeq
	pageOptions.Limit = limit
	fields, err := eventFieldModeFrom(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pageOptions.Fields = fields
	withTree := r.URL.Query().Get("with_tree") == "1"

	facts, err := h.sessionFacts(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(facts.Events) == 0 {
		http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
		return
	}
	var taskThreads map[string]*taskThread
	var thread *taskThread
	if pageOptions.TaskKey != "" {
		taskThreads = buildTaskThreads(facts)
		thread = taskThreads[pageOptions.TaskKey]
		if thread == nil {
			http.Error(w, "task "+strconv.Quote(pageOptions.TaskKey)+" not found in session "+strconv.Quote(sessionID), http.StatusNotFound)
			return
		}
		pageOptions.taskThread = thread
		if pageOptions.TurnsLimit <= 0 {
			pageOptions.TurnsLimit = defaultTurnPageSize
		}
	}

	response := buildRecordResponse(facts, afterSeq, limit, withTree, fields)
	if pageOptions.TurnsLimit > 0 {
		response = buildRecordPageResponse(facts, pageOptions, withTree)
	}
	if fields == fieldsFull || fields == fieldsBlob {
		// Expand the blob bodies (checkpoint messages): full stays capped at
		// 256KB, blob is the uncapped on-demand channel.
		if events, ok := response["events"].([]eventView); ok {
			restoreBlobBodies(r.Context(), h.files, sessionID, events, fields == fieldsFull)
		}
	}
	if thread != nil {
		applyTaskRecordScope(facts, thread, taskThreads, pageOptions.TaskKey, response)
	}
	// The record's session line is folded from events; ask the runtime for the
	// live answer so an idle-looking snapshot does not hide a running Team.
	if h.runtime != nil {
		if session, statusErr := h.sessionStatus(r.Context(), sessionID); statusErr == nil && session.Status != "" {
			if view, ok := response["session"].(map[string]any); ok {
				view["status"] = string(session.Status)
			}
		}
	}
	writeJSON(w, response)
}

// HandleSessionNodes returns the session's execution tree.
//
// Only the tree view reads it: the transcript groups turns by `turn_parents`
// and labels calls by `call_agents`, both of which travel with the record.
func (h *Handler) HandleSessionNodes(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if strings.TrimSpace(sessionID) == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	taskKey, taskErr := taskKeyFromQuery(r.URL.Query())
	if taskErr != nil {
		http.Error(w, taskErr.Error(), http.StatusBadRequest)
		return
	}
	if h.sessions == nil || h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	facts, err := h.sessionFacts(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(facts.Events) == 0 {
		http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
		return
	}
	var thread *taskThread
	if taskKey != "" {
		thread = buildTaskThreads(facts)[taskKey]
		if thread == nil {
			http.Error(w, "task "+strconv.Quote(taskKey)+" not found in session "+strconv.Quote(sessionID), http.StatusNotFound)
			return
		}
	}
	causes, userTurns, origins := turnTreeMaps(facts)
	nodes := projectSessionNodes(facts, causes, userTurns, origins)
	if thread != nil {
		nodes = filterNodesForTask(nodes, thread)
	}
	latest := int64(0)
	if n := len(facts.Events); n > 0 {
		latest = facts.Events[n-1].Seq
	}
	writeJSON(w, map[string]any{
		"session_id": facts.FlowSessionID,
		"nodes":      nodes,
		"latest_seq": latest,
	})
}

// HandleTurnEvents returns the events of one user-visible turn, whole.
//
// The record page sends a long turn folded: its question and its answer, with
// the process left out. This is where the process comes from when a reader asks
// for it. A turn longer than one response pages here by after_seq.
func (h *Handler) HandleTurnEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	turnID := strings.TrimSpace(r.PathValue("turn_id"))
	if strings.TrimSpace(sessionID) == "" || turnID == "" {
		http.Error(w, "session id and turn id are required", http.StatusBadRequest)
		return
	}
	if !sessionIDPattern.MatchString(sessionID) || !sessionIDPattern.MatchString(turnID) {
		http.Error(w, "invalid session or turn id", http.StatusBadRequest)
		return
	}
	if h.sessions == nil || h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	afterSeq, limit, err := turnEventPageFrom(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fields, err := eventFieldModeFrom(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	taskKey := strings.TrimSpace(r.URL.Query().Get("task_key"))
	if len(taskKey) > 200 || strings.ContainsAny(taskKey, "\x00\r\n") {
		http.Error(w, "task_key is not a valid task key", http.StatusBadRequest)
		return
	}

	/* Fast path: a turn whose range turn_index knows is read through the
	 * per-layer byte offset index (ReadEventsRange), without replaying the
	 * whole session. Every uncertainty — a task-filtered view, a turn the
	 * index does not know (a recalled turn), a missing or stale index, a store
	 * without range reads — falls back to the folding path below, which is
	 * the same answer an old session has always had. */
	var all []storage.SessionEvent
	var root string
	indexed := false
	latestIndexed := int64(0)
	if taskKey == "" {
		if rng, ok := sessionlist.TurnRangeFor(h.files, sessionID, turnID); ok {
			if rangeReader, ok := h.sessions.(eventRangeReader); ok {
				// The page is served by reading only the part of the turn the
				// caller has not seen yet; the covered range stops at the turn's
				// last seq instead of its first.
				from := rng.FirstSeq
				if afterSeq >= from {
					from = afterSeq + 1
				}
				if from > rng.LastSeq {
					all, root, indexed, latestIndexed = nil, rng.Root, true, rng.LastSeq
				} else if ranged, readErr := readTurnEventsRange(r.Context(), rangeReader, sessionID, rng, from); readErr == nil {
					// The range holds every layer's events whose seq falls inside
					// it; keep the turns the group names (the same membership the
					// folding path groups by) and drop the rest.
					kept := narrowTurnEvents(ranged, rng.TurnIDs)
					if len(kept) > 0 || rng.LastSeq == rng.FirstSeq || from > rng.FirstSeq {
						all, root, indexed, latestIndexed = kept, rng.Root, true, rng.LastSeq
					}
				}
			}
		}
	}
	if !indexed {
		facts, err := h.sessionFacts(r.Context(), sessionID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if len(facts.Events) == 0 {
			http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
			return
		}

		all, root = turnEvents(facts, turnID, agent.RecalledTurnIDs(facts.Events))
		/* A folded turn opened from a task view has to expand to that task's
		 * events only, the same thread the page was filtered to. */
		if taskKey != "" {
			thread := buildTaskThreads(facts)[taskKey]
			if thread == nil {
				http.Error(w, "task "+strconv.Quote(taskKey)+" not found in session "+strconv.Quote(sessionID), http.StatusNotFound)
				return
			}
			kept := make([]storage.SessionEvent, 0, len(all))
			for _, event := range all {
				if thread.keepsEvent(event, root) {
					kept = append(kept, event)
				}
			}
			all = kept
		}
	}
	events := make([]eventView, 0, min(limit, len(all)))
	truncated := 0
	for _, event := range all {
		if event.Seq <= afterSeq {
			continue
		}
		if len(events) >= limit {
			truncated++
			continue
		}
		events = append(events, projectEvent(event, fields))
	}
	if fields == fieldsFull {
		// A full payload whose messages live in a blob is expanded here: the
		// summary page keeps the reference, this read carries the body, still
		// bounded by the >256KB cap full mode has always applied.
		restoreBlobBodies(r.Context(), h.files, sessionID, events, true)
	}
	if fields == fieldsBlob {
		// blob is the uncapped on-demand read.
		restoreBlobBodies(r.Context(), h.files, sessionID, events, false)
	}

	latest := int64(0)
	if n := len(all); n > 0 {
		latest = all[n-1].Seq
	}
	if indexed && latestIndexed > latest {
		latest = latestIndexed
	}
	writeJSON(w, map[string]any{
		"turn_id":    turnID,
		"root_id":    root,
		"events":     events,
		"latest_seq": latest,
		"truncated":  truncated,
	})
}

// eventRangeReader is what the turn-events fast path needs from the session
// writer: the byte-offset range read over one layer.
type eventRangeReader interface {
	ReadEventsRange(ctx context.Context, sessionID string, layer storage.EventLayer, fromSeq, toSeq int64) ([]storage.SessionEvent, error)
}

// readTurnEventsRange reads one turn's events layer by layer through the
// byte-offset index and merges them back into sequence order. The covered
// range starts at fromSeq: a page that already showed the earlier events reads
// only the rest of the turn.
func readTurnEventsRange(
	ctx context.Context,
	reader eventRangeReader,
	sessionID string,
	rng sessionlist.TurnRange,
	fromSeq int64,
) ([]storage.SessionEvent, error) {
	merged := make([]storage.SessionEvent, 0, 8)
	for _, layer := range []storage.EventLayer{storage.LayerFlow, storage.LayerTeam, storage.LayerAgent} {
		events, err := reader.ReadEventsRange(ctx, sessionID, layer, fromSeq, rng.LastSeq)
		if err != nil {
			return nil, err
		}
		merged = append(merged, events...)
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
	return merged, nil
}

// narrowTurnEvents keeps the events that belong to one of the turn ids: an
// indexed span can hold lines of a sibling turn (another turn sharing the
// root), and the folding path never includes those.
func narrowTurnEvents(events []storage.SessionEvent, turnIDs []string) []storage.SessionEvent {
	if len(turnIDs) == 0 {
		return events
	}
	member := make(map[string]bool, len(turnIDs))
	for _, id := range turnIDs {
		member[id] = true
	}
	kept := make([]storage.SessionEvent, 0, len(events))
	for _, event := range events {
		if member[event.FlowTurnID] {
			kept = append(kept, event)
		}
	}
	return kept
}

// HandleTrace serves one session's span tree.
//
// The events already contain every identity and (since model rounds carry their own
// duration) every measurement; what they do not contain is the pairing. Doing that
// pairing once, here, is what lets the page, the Record tool and a curl agree on
// where the time went, instead of each client deriving its own answer.
func (h *Handler) HandleTrace(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if strings.TrimSpace(sessionID) == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if h.sessions == nil || h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}

	facts, err := h.sessionFacts(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(facts.Events) == 0 {
		http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
		return
	}

	writeJSON(w, trace.Build(sessionID, facts.Events))
}

// buildRecordResponse turns observations into the page's shape. Split out so a
// test can assert the projection without an HTTP round trip.
func buildRecordResponse(facts *eval.SessionFacts, afterSeq int64, limit int, withTree bool, fields eventFieldMode) map[string]any {
	if limit <= 0 {
		limit = 500
	}
	// A recalled turn is not part of the conversation any more: its events stop
	// being sent, and the marker event itself goes with them unless the caller
	// asked for the full history.
	recalled := agent.RecalledTurnIDs(facts.Events)
	events := make([]eventView, 0, limit)
	truncated := 0
	for _, event := range facts.Events {
		if event.Seq <= afterSeq {
			continue
		}
		if recalled[event.FlowTurnID] {
			continue
		}
		if len(events) >= limit {
			truncated++
			continue
		}
		events = append(events, projectEvent(event, fields))
	}

	response := sessionScopedView(facts, recalled, withTree)
	response["events"] = events
	response["truncated"] = truncated
	response["after_seq"] = afterSeq
	return response
}

// buildRecordPageResponse is the turn-paged record: the same session-scoped
// facts, carrying only the turns that fit the page.
func buildRecordPageResponse(facts *eval.SessionFacts, opts recordPageOptions, withTree bool) map[string]any {
	recalled := agent.RecalledTurnIDs(facts.Events)
	response := sessionScopedView(facts, recalled, withTree)
	for key, value := range buildTurnPageView(facts, opts, recalled) {
		response[key] = value
	}
	response["after_seq"] = int64(0)
	return response
}

// applyTaskRecordScope narrows a record response to one task's thread: the
// facts, the pending human request, the recall cursor and the task header.
// The task view reads the filtered projection, and the record and head
// endpoints have to agree on it.
func applyTaskRecordScope(
	facts *eval.SessionFacts,
	thread *taskThread,
	taskThreads map[string]*taskThread,
	taskKey string,
	response map[string]any,
) {
	recalled := agent.RecalledTurnIDs(facts.Events)
	groups, sessionEvents := groupEventsByTurn(facts, recalled)
	groups = filterGroupsForTask(groups, thread)
	sessionEvents = filterSessionEventsForTask(sessionEvents, thread)
	scoped := taskScopedFacts(facts, thread, groups, sessionEvents)
	scopedFacts := projectFacts(scoped)
	scopedFacts.Turns = len(thread.rootList)
	response["facts"] = scopedFacts
	response["pending_input"] = pendingInput(scoped.Events)
	response["pending_approval"] = pendingApproval(scoped.Events)
	response["recallable_turn_id"] = ""
	response["task"] = recordTaskViewOf(taskThreads, taskKey)
}

// callAgentView is one team call and the agent that ran it.
type callAgentView struct {
	Team  string `json:"team"`
	Call  string `json:"call"`
	Agent string `json:"agent"`
}

// sessionScopedView is what the record says about the session itself: header,
// KPIs, the links the transcript groups and labels by, and the states a reader
// can act on.
//
// None of it is paginated. The KPIs are derived from the whole timeline in any
// case, and the transcript's turn grouping has to cover the turns a page loads
// later. The execution tree is the one piece left out unless the caller asked
// for it (withTree): it is drawn by the tree view only.
func sessionScopedView(facts *eval.SessionFacts, recalled map[string]bool, withTree bool) map[string]any {
	// A dispatched Team runs as its own FlowTurn, so the tree would otherwise
	// show one user question as several sibling turns. CausedBy reattaches them.
	causes, userTurns, origins := turnTreeMaps(facts)

	latest := int64(0)
	if n := len(facts.Events); n > 0 {
		latest = facts.Events[n-1].Seq
	}
	view := map[string]any{
		"session": sessionView(facts, recalled),
		// Causes travel on their own because the transcript groups turns by
		// them: a page that ships only its newest turns still has to put a
		// dispatch under the question that asked for it.
		"turn_parents": causes,
		"call_agents":  callAgents(facts),
		"facts":        projectFacts(facts),
		"latest_seq":   latest,
		// A session can stop for a person in two ways: a question and an
		// approval. Neither is derivable from the projected events without
		// knowing where the request hides, so the projection answers both once
		// and the renderer only has to draw them.
		"pending_input":    pendingInput(facts.Events),
		"pending_approval": pendingApproval(facts.Events),
		// The turn the page may offer to take back, decided here rather than in
		// the browser: "is it the latest, is it finished, did the summary already
		// swallow it" is the same rule the endpoint enforces, and two
		// implementations of it would drift into a button that always fails.
		"recallable_turn_id": recallableTurnID(facts, recalled),
	}
	if withTree {
		view["nodes"] = projectSessionNodes(facts, causes, userTurns, origins)
	}
	return view
}

// turnTreeMaps are the per-turn facts the tree and the transcript grouping
// both read from the observer's FlowTurns.
func turnTreeMaps(facts *eval.SessionFacts) (causes map[string]string, userTurns map[string]bool, origins map[string]string) {
	causes = make(map[string]string, len(facts.FlowTurns))
	userTurns = make(map[string]bool, len(facts.FlowTurns))
	origins = make(map[string]string, len(facts.FlowTurns))
	for _, turn := range facts.FlowTurns {
		if turn.CausedBy != "" {
			causes[turn.FlowTurnID] = turn.CausedBy
		}
		userTurns[turn.FlowTurnID] = isUserTurn(turn)
		origins[turn.FlowTurnID] = turn.Origin
	}
	return causes, userTurns, origins
}

// projectSessionNodes builds the execution tree the tree view draws.
func projectSessionNodes(facts *eval.SessionFacts, causes map[string]string, userTurns map[string]bool, origins map[string]string) []nodeView {
	nodes := make([]nodeView, 0, 32)
	if facts.Graph == nil {
		return nodes
	}
	sessions := indexTeamSessions(facts.Events)
	for _, node := range facts.Graph.NodesOfKind(eval.NodeFlowSession) {
		nodes = append(nodes, projectNode(node))
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeFlowTurn) {
		view := projectNode(node)
		view.UserTurn = userTurns[node.ID]
		view.Origin = origins[node.ID]
		if cause, ok := causes[node.ID]; ok {
			view.Parent = cause
		}
		nodes = append(nodes, view)
	}
	// The Team session is a level of the tree, not an implementation detail:
	// it is what a reader names ("the second analyze instance") and what the
	// turn events point at. It hangs off the Flow session (lifetime), and the
	// dispatch edge says which session started it.
	for _, node := range facts.Graph.NodesOfKind(eval.NodeTeamSession) {
		view := projectNode(node)
		if info := sessions[node.ID]; info != nil {
			view.Instance = info.Instance
			view.TaskKey = info.TaskKey
			view.Lifecycle = info.Lifecycle
			view.DispatchCount = info.DispatchCount
			view.DispatchedBy = info.DispatchedBy
			view.DispatchedByCall = info.DispatchedByCall
		}
		nodes = append(nodes, view)
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeTeamTurn) {
		nodes = append(nodes, projectNode(node))
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeCallTurn) {
		nodes = append(nodes, projectNode(node))
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeAgentSession) {
		nodes = append(nodes, projectNode(node))
	}
	return nodes
}

// callAgents lists which agent ran each team call in this session: the label
// the transcript signs a message with. Only the three ids travel here; the
// tree that also carries timing and status is fetched on its own.
func callAgents(facts *eval.SessionFacts) []callAgentView {
	out := make([]callAgentView, 0, 8)
	if facts.Graph == nil {
		return out
	}
	seen := make(map[string]bool, 8)
	collect := func(node *eval.Node) {
		if node.TeamID == "" || node.CallID == "" || node.AgentID == "" {
			return
		}
		key := node.TeamID + "\x00" + node.CallID
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, callAgentView{Team: node.TeamID, Call: node.CallID, Agent: node.AgentID})
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeCallTurn) {
		collect(node)
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeAgentSession) {
		collect(node)
	}
	return out
}

// recallableTurnID is the user turn a recall would accept right now, or "".
//
// Only the latest user turn qualifies: taking back a turn in the middle leaves
// every later turn standing on something that no longer exists.
func recallableTurnID(facts *eval.SessionFacts, recalled map[string]bool) string {
	// The latest user turn that still exists: after a recall the previous turn
	// becomes the candidate, so two recalls in a row work.
	candidate := ""
	for i := len(facts.FlowTurns) - 1; i >= 0; i-- {
		turn := facts.FlowTurns[i]
		if turn.Origin != "" && turn.Origin != "user" {
			continue
		}
		if recalled[turn.FlowTurnID] {
			continue
		}
		candidate = turn.FlowTurnID
		break
	}
	target := findTurnFact(facts.FlowTurns, candidate)
	if target == nil || target.FinishedAt.IsZero() {
		return ""
	}
	var callTurnIDs []string
	for _, teamTurn := range target.TeamTurns {
		if teamTurn.FinishedAt.IsZero() {
			return ""
		}
		for _, call := range teamTurn.Calls {
			if call.CallTurnID != "" {
				callTurnIDs = append(callTurnIDs, call.CallTurnID)
			}
		}
	}
	if agent.CompactionCoversRecall(facts.Events, callTurnIDs, map[string]bool{candidate: true}) {
		return ""
	}
	return candidate
}

func findTurnFact(turns []eval.FlowTurnFact, flowTurnID string) *eval.FlowTurnFact {
	for i := range turns {
		if turns[i].FlowTurnID == flowTurnID {
			return &turns[i]
		}
	}
	return nil
}

// pendingInput returns the question the session is paused on, or nil.
//
// The request lives in the agent turn that asked; a later turn means it was
// answered. Older sessions carry it only inside Checkpoint — a structure meant
// for resume — so that shape stays readable as a fallback instead of losing the
// form for every conversation recorded before the field existed.
func pendingInput(events []storage.SessionEvent) map[string]any {
	var pending map[string]any
	var seq int64
	for _, event := range events {
		switch event.Type {
		case "session.agent_turn.idle":
			call, _ := event.Payload["call_result"].(map[string]any)
			if call == nil || call["status"] != "waiting_input" {
				continue
			}
			if request, ok := call["pending_input"].(map[string]any); ok {
				pending, seq = request, event.Seq
				continue
			}
			checkpoint, _ := call["checkpoint"].(map[string]any)
			if checkpoint == nil {
				continue
			}
			if request, ok := checkpoint["pending_input"].(map[string]any); ok {
				pending, seq = request, event.Seq
			}
		case "session.turn.started":
			if event.Seq > seq {
				pending = nil
			}
		}
	}
	return pending
}

// pendingApproval returns the approval the session is blocked on, or nil.
//
// An approval has its own event family: requested carries the tool call that
// needs the decision, resolved clears it. Without this field the page showed
// "waiting" with nothing to act on.
func pendingApproval(events []storage.SessionEvent) map[string]any {
	var pending map[string]any
	var seq int64
	for _, event := range events {
		switch event.Type {
		case "session.approval.requested":
			if approval, ok := event.Payload["approval"].(map[string]any); ok {
				pending, seq = approval, event.Seq
			}
		case "session.approval.resolved", "session.turn.started":
			if event.Seq > seq {
				pending = nil
			}
		}
	}
	return pending
}

// sessionView is the record's session header.
//
// It carries the status, not just the id: a page that knows the conversation is
// settled does not need to hold an event stream open for it. The status comes
// from the session node the correlation graph already builds, so no second pass
// over the events is needed.
func sessionView(facts *eval.SessionFacts, recalled map[string]bool) map[string]any {
	view := map[string]any{"id": facts.FlowSessionID}
	// The page needs the name up front rather than derived from whichever turns
	// it happened to load: a paged record starts at the newest turn, so a title
	// read from that page would be the latest question instead of the first.
	if title := sessionTitle(facts, recalled); title != "" {
		view["title"] = title
	}
	if facts.Graph == nil {
		return view
	}
	for _, node := range facts.Graph.NodesOfKind(eval.NodeFlowSession) {
		if node.ID != facts.FlowSessionID || node.Status == "" {
			continue
		}
		view["status"] = string(node.Status)
		break
	}
	return view
}

// sessionTitle is the name the page shows for a conversation: the last name
// someone typed wins, otherwise the first user input that still counts.
//
// Read from the whole timeline, not from the loaded page: the record is paged
// from the newest turn, so a name derived from the page would be the latest
// question, and would move as older turns load. A recalled turn does not count —
// the name never quotes a message the reader took back — and a turn the engine
// started on its own (a dispatch, a continuation) carries shorthand as input,
// not a question.
func sessionTitle(facts *eval.SessionFacts, recalled map[string]bool) string {
	var named, firstInput string
	for _, event := range facts.Events {
		if recalled[event.FlowTurnID] {
			continue
		}
		switch event.Type {
		case types.EventFlowSessionCreated, types.EventFlowSessionUpdated:
			record, _ := event.Payload["session"].(map[string]any)
			if title, _ := record["title"].(string); strings.TrimSpace(title) != "" {
				named = strings.TrimSpace(title)
			}
		case types.EventFlowTurnStarted:
			if firstInput != "" {
				continue
			}
			turn, _ := event.Payload["turn"].(map[string]any)
			if origin, _ := turn["origin"].(string); origin != "" && origin != "user" {
				continue
			}
			if input, _ := event.Payload["input"].(string); strings.TrimSpace(input) != "" {
				firstInput = strings.TrimSpace(input)
			}
		}
	}
	name := named
	if name == "" {
		name = firstInput
	}
	// The list truncates the same way, so a long question ends at the same place
	// in the row and in the page header.
	return truncateRunes(strings.Join(strings.Fields(name), " "), sessionlist.TitleMaxRunes)
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

func projectEvent(event storage.SessionEvent, fields eventFieldMode) eventView {
	payload := withProjectedUsage(event).Payload
	view := eventView{
		Seq:           event.Seq,
		Type:          event.Type,
		FlowTurnID:    event.FlowTurnID,
		TeamSessionID: event.TeamSessionID,
		TeamTurnID:    event.TeamTurnID,
		CallTurnID:    event.CallTurnID,
		TeamID:        event.TeamID,
		CallID:        event.CallID,
		CallType:      event.CallType,
		CreatedAt:     event.CreatedAt,
		Payload:       payload,
	}
	if fields == "" {
		fields = fieldsSummary
	}
	if fields == fieldsSummary {
		view.Payload, view.Omitted = omitSummaryFields(payload)
	}
	if fields != fieldsBlob {
		if encoded, err := json.Marshal(view.Payload); err == nil && len(encoded) > maxPayloadBytes {
			view.Payload = map[string]any{
				"truncated": true,
				"bytes":     len(encoded),
				"keys":      payloadKeys(payload),
			}
			view.Truncated = true
		}
	}
	return view
}

// omitSummaryFields drops the payload subtrees that only a dedicated view
// reads and lists what it left out. It copies each map it edits, so the
// event's own payload keeps its stored shape for every other reader.
func omitSummaryFields(payload map[string]any) (map[string]any, []string) {
	if payload == nil {
		return nil, nil
	}
	out := copyMap(payload)
	var omitted []string
	if callResult, ok := payload["call_result"].(map[string]any); ok {
		trimmed, paths := trimCallResult(callResult, "call_result")
		out["call_result"] = trimmed
		omitted = append(omitted, paths...)
	}
	if teamResult, ok := payload["team_result"].(map[string]any); ok {
		trimmed, paths := trimTeamResult(teamResult, "team_result")
		out["team_result"] = trimmed
		omitted = append(omitted, paths...)
	}
	if len(omitted) > 0 {
		out["omitted"] = omitted
	}
	return out, omitted
}

func trimTeamResult(teamResult map[string]any, prefix string) (map[string]any, []string) {
	out := copyMap(teamResult)
	var omitted []string
	if _, ok := out["messages"]; ok {
		delete(out, "messages")
		omitted = append(omitted, prefix+".messages")
	}
	if callResults, ok := teamResult["call_results"].(map[string]any); ok {
		trimmed := make(map[string]any, len(callResults))
		for id, raw := range callResults {
			callResult, ok := raw.(map[string]any)
			if !ok {
				trimmed[id] = raw
				continue
			}
			next, paths := trimCallResult(callResult, prefix+".call_results."+id)
			trimmed[id] = next
			omitted = append(omitted, paths...)
		}
		out["call_results"] = trimmed
	}
	return out, omitted
}

// trimCallResult keeps what the transcript and the pending-request cards read:
// status, reply, error, usage, pending_input and pending_approval travel, while
// the payload-sized subtrees are dropped. checkpoint keeps its id/status and
// pending_* fields; only its messages are left out.
func trimCallResult(callResult map[string]any, prefix string) (map[string]any, []string) {
	out := copyMap(callResult)
	var omitted []string
	for _, field := range []string{"messages", "records", "workspace_ops", "requests"} {
		if _, ok := out[field]; ok {
			delete(out, field)
			omitted = append(omitted, prefix+"."+field)
		}
	}
	if checkpoint, ok := callResult["checkpoint"].(map[string]any); ok {
		if _, has := checkpoint["messages"]; has {
			trimmed := copyMap(checkpoint)
			delete(trimmed, "messages")
			out["checkpoint"] = trimmed
			omitted = append(omitted, prefix+".checkpoint.messages")
		} else if _, has := checkpoint["messages_blob"]; has {
			// The body already lives in a blob; the summary keeps the reference
			// and its size/count metadata, and marks the body as omitted.
			omitted = append(omitted, prefix+".checkpoint.messages")
		}
	}
	return out, omitted
}

func copyMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// maxBlobExpandBytes bounds the decompressed blob bytes one response expands
// across all its events: a page asking for bodies can hold several events, and
// each single blob is already limited by storage.MaxBlobReadBytes.
const maxBlobExpandBytes = 32 << 20

// restoreBlobBodies replaces every blob reference in the page's payloads with
// its body. It runs for the two channels that ask for a payload body:
// fields=blob (bypasses the projection's 256KB cap, the on-demand read) and
// fields=full (still bounded by maxPayloadBytes, the cap full mode has always
// promised). Both share one decode budget per request, so a page carrying more
// bodies than fit leaves the rest as references and lists them in omitted,
// instead of expanding the whole page into memory.
func restoreBlobBodies(ctx context.Context, store storage.FileStore, sessionID string, events []eventView, capEnforced bool) {
	if store == nil {
		return
	}
	budget := storage.NewBlobBudget(maxBlobExpandBytes)
	for index := range events {
		resolved, omitted := storage.ResolveEventPayload(ctx, store, sessionID, events[index].Payload, budget)
		events[index].Payload = resolved
		if len(omitted) > 0 {
			events[index].Omitted = append(events[index].Omitted, omitted...)
			withOmitted := copyMap(resolved)
			withOmitted["omitted"] = append(existingOmitted(resolved), omitted...)
			events[index].Payload = withOmitted
		}
		if !capEnforced {
			continue
		}
		encoded, err := json.Marshal(events[index].Payload)
		if err != nil || len(encoded) <= maxPayloadBytes {
			continue
		}
		events[index].Payload = map[string]any{
			"truncated": true,
			"bytes":     len(encoded),
			"keys":      payloadKeys(resolved),
		}
		events[index].Truncated = true
	}
}

// existingOmitted returns the payload's omitted list when it carries one.
func existingOmitted(payload map[string]any) []string {
	switch typed := payload["omitted"].(type) {
	case []string:
		return append([]string{}, typed...)
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

func payloadKeys(payload map[string]any) []string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	return keys
}

func projectNode(node *eval.Node) nodeView {
	view := nodeView{
		ID:            node.ID,
		Kind:          string(node.Kind),
		Parent:        node.Parent,
		Children:      node.Children,
		Status:        string(node.Status),
		FirstSeq:      node.FirstSeq,
		LastSeq:       node.LastSeq,
		Attempt:       node.Attempt,
		FlowTurnID:    node.FlowTurnID,
		TeamSessionID: node.TeamSessionID,
		TeamTurnID:    node.TeamTurnID,
		CallID:        node.CallID,
		CallType:      node.CallType,
		AgentID:       node.AgentID,
		TeamID:        node.TeamID,
		FlowSessionID: node.FlowSessionID,
	}
	if !node.StartedAt.IsZero() {
		started := node.StartedAt
		view.StartedAt = &started
	}
	if !node.FinishedAt.IsZero() {
		finished := node.FinishedAt
		view.FinishedAt = &finished
	}
	return view
}

// isUserTurn reports whether a FlowTurn started from a user message.
//
// Origin is the direct answer. Records written before Origin existed carry the
// user's text as Input and nothing else, so a non-empty Input stands in for
// them; a turn with neither is a Team dispatch the engine numbered as a Flow
// turn, and counting it would make one question look like four.
func isUserTurn(turn eval.FlowTurnFact) bool {
	switch turn.Origin {
	case "user":
		return true
	case "":
		return strings.TrimSpace(turn.Input) != ""
	default:
		return false
	}
}

func projectFacts(facts *eval.SessionFacts) factsView {
	view := factsView{}
	usage := facts.Usage()
	view.InputTokens = usage.PromptTokens
	view.OutputTokens = usage.CompletionTokens
	// Two providers, two spellings of one fact, and one gateway that sends both
	// for the same request — hence the shared accessor rather than a sum here.
	view.CacheHitTokens = usage.CacheHitTokens()
	view.CacheMissTokens = usage.PromptCacheMissTokens
	view.PromptCacheHitTokens = usage.PromptCacheHitTokens
	view.CacheReadInputTokens = usage.CacheReadInputTokens
	view.CacheHitRate, view.CacheReported = usage.CacheHitRate()

	models := make(map[string]bool)
	for _, turn := range facts.FlowTurns {
		if isUserTurn(turn) {
			view.Turns++
		} else {
			view.InternalTurns++
		}
		view.TeamTurns += len(turn.TeamTurns)
		for _, teamTurn := range turn.TeamTurns {
			view.Calls += len(teamTurn.Calls)
			for _, call := range teamTurn.Calls {
				view.ToolCalls += call.ToolCalls
				view.ToolFailure += call.ToolFailures
			}
		}
	}
	for _, event := range facts.Events {
		switch event.Type {
		case types.EventContextCompacted:
			view.Compactions++
		case types.EventMailboxMessageEnqueued:
			view.Mailbox++
		case types.EventAgentModelResponse:
			if model, ok := event.Payload["model"].(string); ok && model != "" {
				models[model] = true
			}
		}
	}
	for model := range models {
		view.Models = append(view.Models, model)
	}
	return view
}

// HandleWebStatic serves the embedded page.
//
// Every path resolves inside the embed FS. There is no http.Dir and no path
// join against a variable, so a traversal attempt can only ever miss and 404 —
// it cannot read a file the binary did not ship.
