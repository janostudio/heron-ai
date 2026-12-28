package view

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Defaults for a turn page. MaxEvents and MaxBytes are per turn, not per page:
// one turn can carry hundreds of tool-call events, and a page counted only in
// turns would still hand over megabytes for a conversation whose turns are few
// and whose turns are long.
const (
	defaultTurnPageSize   = 10
	maxTurnPageSize       = 100
	defaultTurnEvents     = 200
	maxTurnEvents         = 2000
	defaultTurnBytes      = 256 << 10
	maxTurnBytes          = 4 << 20
	defaultTurnEventLimit = 200
	maxTurnEventLimit     = 1000
)

// recordPageOptionsFrom reads a page request. A caller that sends none of the
// turn parameters keeps receiving the flat event page it has always received,
// so an older page is not required to change in the same release.
func recordPageOptionsFrom(query url.Values) (recordPageOptions, error) {
	opts := recordPageOptions{MaxEvents: defaultTurnEvents, MaxBytes: defaultTurnBytes}

	if raw := query.Get("limit_turns"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return opts, fmt.Errorf("limit_turns must be a non-negative integer")
		}
		opts.TurnsLimit = min(parsed, maxTurnPageSize)
	}
	if raw := query.Get("before"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			return opts, fmt.Errorf("before must be a non-negative integer")
		}
		opts.Before = parsed
		// A cursor without a size still asks for a page, not for everything
		// older than the cursor.
		if opts.TurnsLimit == 0 {
			opts.TurnsLimit = defaultTurnPageSize
		}
	}
	if raw := query.Get("max_events"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return opts, fmt.Errorf("max_events must be a positive integer")
		}
		opts.MaxEvents = min(parsed, maxTurnEvents)
	}
	if raw := query.Get("max_bytes"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return opts, fmt.Errorf("max_bytes must be a positive integer")
		}
		opts.MaxBytes = min(parsed, maxTurnBytes)
	}
	if raw := strings.TrimSpace(query.Get("task_key")); raw != "" {
		if len(raw) > 200 || strings.ContainsAny(raw, "\x00\r\n") {
			return opts, fmt.Errorf("task_key is not a valid task key")
		}
		opts.TaskKey = raw
	}
	return opts, nil
}

// turnEventPageFrom reads the paging parameters of one expanded turn.
func turnEventPageFrom(query url.Values) (int64, int, error) {
	afterSeq := int64(0)
	if raw := query.Get("after_seq"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			return 0, 0, fmt.Errorf("after_seq must be a non-negative integer")
		}
		afterSeq = parsed
	}
	limit := defaultTurnEventLimit
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return 0, 0, fmt.Errorf("limit must be a positive integer")
		}
		limit = min(parsed, maxTurnEventLimit)
	}
	return afterSeq, limit, nil
}

// recordPageOptions is one request for a slice of a session's history.
type recordPageOptions struct {
	// AfterSeq and Limit are the flat event page: the shape the page used before
	// a turn was a unit of paging, kept for a caller that has not moved yet.
	AfterSeq int64
	Limit    int
	// TurnsLimit > 0 pages by user-visible turn instead of by event.
	TurnsLimit int
	// Before returns the page that ends before this sequence; zero means the
	// newest page, which is what an opening reader needs.
	Before int64
	// MaxEvents and MaxBytes fold a turn that would otherwise dominate the page.
	MaxEvents int
	MaxBytes  int
	// TaskKey restricts the page to one task's thread. The thread itself is
	// derived once by the handler and handed in so the page and the response
	// header cannot disagree.
	TaskKey    string
	taskThread *taskThread
	// Fields is how much of each event's payload the page sends; it decides
	// what the page budget is measured against.
	Fields eventFieldMode
}

// turnPage is one user-visible turn: the question the user asked plus every
// execution turn it started.
//
// The grouping is what makes "10 messages" mean ten questions. A dispatch to a
// Team and the continuation after a tool result are FlowTurns too, and counting
// them as separate units puts one question across four pages.
type turnPage struct {
	root   string
	events []storage.SessionEvent
	first  int64
	last   int64
}

// buildTurnPageView answers the page-by-turn request: the newest (or the ones
// before a cursor) turns, each folded down to its question and answer when it
// would otherwise carry more than a page's worth of events or bytes.
func buildTurnPageView(facts *eval.SessionFacts, opts recordPageOptions, recalled map[string]bool) map[string]any {
	if opts.TurnsLimit <= 0 {
		opts.TurnsLimit = defaultTurnPageSize
	}
	if opts.MaxEvents <= 0 {
		opts.MaxEvents = defaultTurnEvents
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = defaultTurnBytes
	}
	groups, sessionEvents := groupEventsByTurn(facts, recalled)
	if opts.TaskKey != "" {
		if opts.taskThread == nil {
			groups, sessionEvents = nil, nil
		} else {
			groups = filterGroupsForTask(groups, opts.taskThread)
			sessionEvents = filterSessionEventsForTask(sessionEvents, opts.taskThread)
		}
	}

	cut := len(groups)
	if opts.Before > 0 {
		for i, group := range groups {
			if group.first >= opts.Before {
				cut = i
				break
			}
		}
	}

	start := cut
	// The page budget is the per-turn budget times the number of turns a page
	// may hold: a page of ten small turns is normal, ten turns at the per-turn
	// ceiling is not, and the newest turn is always sent so that a page is
	// never empty.
	pageBudget := opts.MaxBytes * 4
	spent := 0
	for start > 0 && cut-start < opts.TurnsLimit {
		next := groups[start-1]
		size := estimateEventBytes(next.events, opts.Fields)
		if cut-start > 0 && spent+size > pageBudget {
			break
		}
		spent += size
		start--
	}
	selected := groups[start:cut]

	events := make([]eventView, 0, len(sessionEvents)+defaultTurnEvents)
	foldedEvents := 0
	for _, event := range sessionEvents {
		events = append(events, projectEvent(event, opts.Fields))
	}
	turns := make([]turnPageView, 0, len(selected))
	turnUsage := make(map[string]any)
	sessions := indexTeamSessions(facts.Events)
	for _, group := range selected {
		kept, folded := foldTurnEvents(group.events, opts.MaxEvents, opts.MaxBytes, opts.Fields)
		foldedEvents += folded
		for _, event := range kept {
			events = append(events, projectEvent(event, opts.Fields))
		}
		pageTurn := projectTurnPage(facts, group, len(group.events), folded, sessions)
		if opts.taskThread != nil && !opts.taskThread.flowTurns[group.root] {
			// The question turn's cost belongs to the shared entry that routed
			// it, not to the task; keeping it would report the dispatcher's
			// usage under the task's question row.
			pageTurn.Usage = nil
			pageTurn.Models = nil
		}
		turns = append(turns, pageTurn)
		collectTurnUsage(facts, group, turnUsage)
	}
	if opts.taskThread != nil {
		for id := range turnUsage {
			if !opts.taskThread.flowTurns[id] {
				delete(turnUsage, id)
			}
		}
	}

	oldest := int64(0)
	if len(selected) > 0 {
		oldest = selected[0].first
	}
	return map[string]any{
		"turns": turns,
		"page": map[string]any{
			"turns_limit":      opts.TurnsLimit,
			"oldest_first_seq": oldest,
			"has_more_before":  start > 0,
			"session_events":   len(sessionEvents),
			"folded_events":    foldedEvents,
		},
		// truncated keeps its old meaning for a client that predates this
		// shape: events the server did not hand over.
		"truncated": foldedEvents,
		"events":    events,
		// One entry per FlowTurn inside the page, keyed by id: the client draws a
		// dispatch or a continuation as its own block, and a folded page sends no
		// events for either of them to sum.
		"turn_usage": turnUsage,
	}
}

// groupEventsByTurn splits the timeline into user-visible turns and the events
// that belong to no turn at all (session created/renamed, which carry no
// flow_turn_id and would otherwise be dropped from every page).
func groupEventsByTurn(facts *eval.SessionFacts, recalled map[string]bool) ([]*turnPage, []storage.SessionEvent) {
	roots := turnRoots(facts)
	byRoot := make(map[string]*turnPage, len(roots))
	groups := make([]*turnPage, 0, len(roots))
	sessionEvents := make([]storage.SessionEvent, 0, 2)

	for _, event := range facts.Events {
		if event.FlowTurnID == "" {
			sessionEvents = append(sessionEvents, event)
			continue
		}
		if recalled[event.FlowTurnID] {
			continue
		}
		root := roots[event.FlowTurnID]
		if root == "" {
			root = event.FlowTurnID
		}
		group := byRoot[root]
		if group == nil {
			group = &turnPage{root: root, first: event.Seq}
			byRoot[root] = group
			groups = append(groups, group)
		}
		group.events = append(group.events, event)
		group.last = event.Seq
	}
	return groups, sessionEvents
}

// turnRoots maps every FlowTurn to the user-visible turn it belongs to.
//
// A turn with no cause is its own root: origin=user turns, and the legacy
// records that never recorded a cause.
func turnRoots(facts *eval.SessionFacts) map[string]string {
	parent := make(map[string]string, len(facts.FlowTurns))
	for _, turn := range facts.FlowTurns {
		if turn.CausedBy != "" {
			parent[turn.FlowTurnID] = turn.CausedBy
		}
	}
	roots := make(map[string]string, len(facts.FlowTurns))
	for _, turn := range facts.FlowTurns {
		roots[turn.FlowTurnID] = rootOf(turn.FlowTurnID, parent)
	}
	return roots
}

// rootOf walks the cause chain up to the turn the user asked for. A record
// written by an interrupted process can still hold a loop, so the walk stops at
// the first id it has already seen.
func rootOf(id string, parent map[string]string) string {
	seen := map[string]bool{id: true}
	root := id
	for {
		next := parent[root]
		if next == "" || seen[next] {
			return root
		}
		seen[next] = true
		root = next
	}
}

// foldTurnEvents keeps the question and the answer of a turn that is too large
// to send whole, and reports how many events it left out. A reader who wants
// the process asks for it with the turn endpoint.
func foldTurnEvents(events []storage.SessionEvent, maxEvents, maxBytes int, fields eventFieldMode) ([]storage.SessionEvent, int) {
	if maxEvents <= 0 {
		maxEvents = defaultTurnEvents
	}
	if maxBytes <= 0 {
		maxBytes = defaultTurnBytes
	}
	if len(events) <= maxEvents && estimateEventBytes(events, fields) <= maxBytes {
		return events, 0
	}

	kept := make([]storage.SessionEvent, 0, 4)
	for _, event := range events {
		switch event.Type {
		case types.EventFlowTurnStarted, types.EventFlowTurnEnded, types.EventUserInputInjected:
			kept = append(kept, event)
		}
	}
	if len(kept) == 0 {
		// A turn whose events are all process still needs a row: the oldest one
		// carries the timestamps the page sorts and labels by.
		kept = append(kept, events[0])
	}
	return kept, len(events) - len(kept)
}

// estimateEventBytes sizes a turn before sending it, measured on what the
// response will actually carry: the projected event view, not the stored
// payload. Sizing the raw payload made a page budget that no longer matched
// the bytes sent once the large subtrees are projected away.
func estimateEventBytes(events []storage.SessionEvent, fields eventFieldMode) int {
	total := 0
	for _, event := range events {
		encoded, err := json.Marshal(projectEvent(event, fields))
		if err != nil {
			continue
		}
		total += len(encoded)
	}
	return total
}

// projectTurnPage reports one turn's boundary and what was left out of it.
//
// The Team sessions travel with the page because a folded turn sends only its
// question and its answer: the tree the page draws must not depend on events it
// deliberately did not send.
func projectTurnPage(facts *eval.SessionFacts, group *turnPage, eventCount, folded int, sessions map[string]*teamSessionInfo) turnPageView {
	view := turnPageView{
		ID:           group.root,
		FirstSeq:     group.first,
		LastSeq:      group.last,
		EventCount:   eventCount,
		Folded:       folded > 0,
		FoldedEvents: folded,
		Sessions:     collectTurnSessions(group.events, sessions),
		Calls:        collectTurnCalls(group.events, sessions),
	}
	if turn := findTurnFact(facts.FlowTurns, group.root); turn != nil {
		applyTurnFacts(&view, *turn, group.events)
	}
	return view
}

// collectTurnUsage records what each FlowTurn inside a group spent, keyed by id.
//
// The page's `turns` list is one entry per group; the transcript draws the turns
// inside a group as their own blocks, so each needs its cost under its own id.
func collectTurnUsage(facts *eval.SessionFacts, group *turnPage, out map[string]any) {
	seen := make(map[string]bool, 4)
	for _, event := range group.events {
		id := event.FlowTurnID
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		usage := eventUsage(group.events, id)
		if turn := findTurnFact(facts.FlowTurns, id); turn != nil {
			if turn.Usage.PromptTokens > 0 || turn.Usage.CompletionTokens > 0 {
				usage = turn.Usage
			}
		}
		entry := make(map[string]any, 2)
		if usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
			entry["usage"] = turnUsageView{
				PromptTokens:     usage.PromptTokens,
				CompletionTokens: usage.CompletionTokens,
				CacheHitTokens:   usage.CacheHitTokens(),
				CacheMissTokens:  usage.PromptCacheMissTokens,
			}
		}
		if models := turnModels(group.events, id); len(models) > 0 {
			entry["models"] = models
		}
		if len(entry) > 0 {
			out[id] = entry
		}
	}
}

// applyTurnFacts fills what the page shows for one FlowTurn: when it ran, what
// it spent, which models answered.
//
// The fact's usage is summed from the CallResults the session published. A
// session that talks to the model without going through a Team publishes none —
// its usage exists only on the model_response events, so read those as the
// fallback. A folded page sends no events at all, which is why the numbers have
// to travel with the page instead of being summed by the client.
func applyTurnFacts(view *turnPageView, turn eval.FlowTurnFact, events []storage.SessionEvent) {
	view.Origin = turn.Origin
	view.UserTurn = isUserTurn(turn)
	if !turn.StartedAt.IsZero() {
		started := turn.StartedAt
		view.StartedAt = &started
	}
	if !turn.FinishedAt.IsZero() {
		finished := turn.FinishedAt
		view.EndedAt = &finished
	}
	usage := turn.Usage
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 {
		usage = eventUsage(events, turn.FlowTurnID)
	}
	if usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
		view.Usage = &turnUsageView{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			CacheHitTokens:   usage.CacheHitTokens(),
			CacheMissTokens:  usage.PromptCacheMissTokens,
		}
	}
	view.Models = turnModels(events, turn.FlowTurnID)
}

// eventUsage sums the usage the provider reported for one turn's model calls.
func eventUsage(events []storage.SessionEvent, turnID string) types.TokenUsage {
	var total types.TokenUsage
	for _, event := range events {
		if event.FlowTurnID != turnID || event.Type != types.EventAgentModelResponse {
			continue
		}
		encoded, err := json.Marshal(event.Payload["usage"])
		if err != nil {
			continue
		}
		var usage types.TokenUsage
		if json.Unmarshal(encoded, &usage) != nil {
			continue
		}
		total.PromptTokens += usage.PromptTokens
		total.CompletionTokens += usage.CompletionTokens
		total.PromptCacheHitTokens += usage.PromptCacheHitTokens
		total.PromptCacheMissTokens += usage.PromptCacheMissTokens
		total.CacheReadInputTokens += usage.CacheReadInputTokens
	}
	return total
}

// turnModels lists the models a turn called, in first-seen order.
//
// Read from the turn's events rather than from its fact, because the fact does
// not keep them — and a folded turn sends no events to the page, so the client
// cannot work this out on its own either.
func turnModels(events []storage.SessionEvent, turnID string) []string {
	seen := make(map[string]bool, 2)
	var models []string
	for _, event := range events {
		if event.FlowTurnID != turnID || event.Type != types.EventAgentModelResponse {
			continue
		}
		model, _ := event.Payload["model"].(string)
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		models = append(models, model)
	}
	return models
}

// turnUsageView is what one turn spent, carried on the page rather than summed
// by the client: a folded turn sends only its question and answer, so the events
// the client would sum never arrive.
type turnUsageView struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CacheHitTokens   int `json:"cache_hit_tokens"`
	CacheMissTokens  int `json:"cache_miss_tokens"`
}

// turnPageView is one turn in the page's own shape.
type turnPageView struct {
	ID           string            `json:"id"`
	FirstSeq     int64             `json:"first_seq"`
	LastSeq      int64             `json:"last_seq"`
	Origin       string            `json:"origin,omitempty"`
	UserTurn     bool              `json:"user_turn,omitempty"`
	StartedAt    *time.Time        `json:"started_at,omitempty"`
	EndedAt      *time.Time        `json:"ended_at,omitempty"`
	EventCount   int               `json:"event_count"`
	Folded       bool              `json:"folded,omitempty"`
	FoldedEvents int               `json:"folded_events,omitempty"`
	Usage        *turnUsageView    `json:"usage,omitempty"`
	Models       []string          `json:"models,omitempty"`
	Sessions     []turnSessionView `json:"sessions,omitempty"`
	Calls        []callView        `json:"calls,omitempty"`
}

// turnEvents returns every event of one user-visible turn, oldest first.
//
// It re-reads the session and groups it the same way the record page does, so
// an expanded turn cannot show a different grouping than the page it was
// expanded from.
func turnEvents(facts *eval.SessionFacts, turnID string, recalled map[string]bool) ([]storage.SessionEvent, string) {
	root := turnRoots(facts)[turnID]
	if root == "" {
		root = turnID
	}
	groups, _ := groupEventsByTurn(facts, recalled)
	for _, group := range groups {
		if group.root == root {
			return group.events, root
		}
	}
	return nil, root
}
