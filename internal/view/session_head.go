package view

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// headTurnBytes is the per-turn byte budget of the first screen. The page
// budget is four turns' worth (see buildTurnPageView), which keeps the whole
// first screen under the 256KB target instead of the ~1MB a record page may
// spend.
const headTurnBytes = 64 << 10

// headMaxBytes is the hard cap of the whole first-screen response: the done
// definition of "the head answer is at most 256KB". The per-turn budget alone
// only bounds the turns; facts, task summaries, topology and the session links
// are added on top, so the assembled body is measured and trimmed to fit.
const headMaxBytes = 256 << 10

// HandleSessionHead answers the first screen of one session in one request:
// the record page (session, facts, links, pending requests, the newest turn
// summaries and their summary-projected events), the row state the sidebar
// shows for it (state, interrupted, recovery_count), the task rail summary and
// the topology snapshot, plus the recovery state the session page used to read
// from /recovery.
//
// Everything else stays on its own endpoint: the tree (/nodes), older pages
// (before=), the delta (after_seq=), a turn's events, the trace, media, the
// config and the task rail's refreshes. The topology is optional: a runtime
// that no longer serves it, or a topology read that fails, leaves the field
// out instead of failing the first screen, so the board keeps its
// event-derived view.
func (h *Handler) HandleSessionHead(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if h.sessions == nil || h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	opts, err := recordPageOptionsFrom(query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fields, err := eventFieldModeFrom(query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The first screen is the summary layer: the large payload bodies are
	// fetched on demand through fields=full or fields=blob on /record or a
	// turn's events endpoint.
	if fields != fieldsSummary {
		http.Error(w, "the head endpoint answers the summary projection only", http.StatusBadRequest)
		return
	}
	opts.Fields = fieldsSummary
	if opts.TurnsLimit <= 0 {
		opts.TurnsLimit = defaultTurnPageSize
	}
	if query.Get("max_bytes") == "" {
		opts.MaxBytes = headTurnBytes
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

	var taskThreads map[string]*taskThread
	var thread *taskThread
	if opts.TaskKey != "" {
		taskThreads = buildTaskThreads(facts)
		thread = taskThreads[opts.TaskKey]
		if thread == nil {
			http.Error(w, "task "+strconv.Quote(opts.TaskKey)+" not found in session "+strconv.Quote(sessionID), http.StatusNotFound)
			return
		}
		opts.taskThread = thread
	}

	// Everything that does not change with the turn page is computed once and
	// folded into each build below, so the measured size is the real answer.
	row := h.headRow(r, sessionID)
	running, interrupted := h.headRecovery(r, sessionID)
	if interrupted == nil {
		interrupted = []types.InterruptedExecution{}
	}
	tasks := sidebarTasksViewWithInterrupted(facts, interrupted)
	topology, hasTopology := h.headTopology(r, sessionID, facts, thread)
	liveStatus := ""
	if h.runtime != nil {
		if session, statusErr := h.sessionStatus(r.Context(), sessionID); statusErr == nil {
			liveStatus = string(session.Status)
		}
	}

	buildHead := func(turnsLimit int) map[string]any {
		pageOpts := opts
		pageOpts.TurnsLimit = turnsLimit
		response := buildRecordPageResponse(facts, pageOpts, false)
		if thread != nil {
			applyTaskRecordScope(facts, thread, taskThreads, opts.TaskKey, response)
		}
		// The page builder reports folded events under truncated for the record
		// page's older clients; the first screen reports what it left out as
		// omitted, the same word the event projection uses.
		if folded, ok := response["truncated"]; ok {
			response["omitted"] = folded
			delete(response, "truncated")
		}
		response["row"] = row
		response["running"] = running
		response["interrupted"] = interrupted
		response["tasks"] = tasks
		if hasTopology {
			response["topology"] = topology
		} else {
			response["topology"] = nil
		}
		if liveStatus != "" {
			if view, ok := response["session"].(map[string]any); ok {
				view["status"] = liveStatus
			}
		}
		// The links only describe the turns on the page, not the whole session.
		narrowHeadLinks(response)
		return response
	}

	response := fitHeadResponse(buildHead, opts.TurnsLimit)
	// How many earlier turns the first screen did not send: the cap and the
	// per-turn budget both leave turns out, and the page says so instead of
	// silently showing fewer.
	omittedTurns := headTotalTurns(facts, opts) - len(headTurns(response))
	if omittedTurns < 0 {
		omittedTurns = 0
	}
	response["omitted_turns"] = omittedTurns
	writeJSON(w, response)
}

// headTotalTurns counts the turns the session has on this page's filter, so the
// response can report how many of them it left out.
func headTotalTurns(facts *eval.SessionFacts, opts recordPageOptions) int {
	recalled := agent.RecalledTurnIDs(facts.Events)
	groups, _ := groupEventsByTurn(facts, recalled)
	if opts.TaskKey != "" {
		if opts.taskThread == nil {
			return 0
		}
		groups = filterGroupsForTask(groups, opts.taskThread)
	}
	return len(groups)
}

// headSize is the encoded length of the response as writeJSON will send it
// (including the trailing newline json.Encoder appends).
func headSize(value any) int {
	encoded, err := json.Marshal(value)
	if err != nil {
		return headMaxBytes + 1
	}
	return len(encoded) + 1
}

// fitHeadResponse keeps the first-screen answer under headMaxBytes.
//
// The turn page already has a per-turn budget, but facts, the task summary,
// the topology snapshot and the session links sit on top of it, so the body is
// measured as a whole: first the turn count is halved twice and re-projected,
// then the oldest turns (with their events) are dropped one at a time, then
// the optional layers give way. The caller reports the turns left out through
// omitted_turns, so the page can point at the walk-back instead of silently
// showing fewer turns.
func fitHeadResponse(build func(turnsLimit int) map[string]any, turnsLimit int) map[string]any {
	response := build(turnsLimit)
	if headSize(response) <= headMaxBytes {
		return response
	}
	limit := turnsLimit
	for round := 0; round < 2 && limit > 1; round++ {
		limit /= 2
		response = build(limit)
		if headSize(response) <= headMaxBytes {
			return response
		}
	}
	for headSize(response) > headMaxBytes && len(headTurns(response)) > 0 {
		if !dropOldestHeadTurn(response) {
			break
		}
	}
	if headSize(response) > headMaxBytes {
		// No turns left to drop: the optional layers go before the facts do.
		response["topology"] = nil
		if headSize(response) > headMaxBytes {
			response["tasks"] = nil
			response["call_agents"] = []callAgentView{}
		}
		if headSize(response) > headMaxBytes {
			response["interrupted"] = []types.InterruptedExecution{}
		}
	}
	if headSize(response) > headMaxBytes {
		// A last skeleton that is small by construction: the session line, the
		// counters, the row and nothing else.
		response = map[string]any{
			"session":    response["session"],
			"facts":      response["facts"],
			"latest_seq": response["latest_seq"],
			"row":        response["row"],
			"turns":      []turnPageView{},
			"events":     []eventView{},
			"omitted":    response["omitted"],
			"topology":   nil,
			"tasks":      nil,
		}
	}
	return response
}

func headTurns(response map[string]any) []turnPageView {
	turns, _ := response["turns"].([]turnPageView)
	return turns
}

// narrowHeadLinks keeps only the turn links the page can draw: turn_parents
// entries that touch a selected turn, and the call→agent labels of the calls
// those turns carry. The full maps describe the whole session and would
// otherwise ship every turn's links on a page that shows ten.
func narrowHeadLinks(response map[string]any) {
	turns := headTurns(response)
	selected := make(map[string]bool, len(turns))
	calls := make(map[string]bool)
	for _, turn := range turns {
		selected[turn.ID] = true
		for _, call := range turn.Calls {
			calls[call.Team+"\x00"+call.CallID] = true
		}
	}
	if parents, ok := response["turn_parents"].(map[string]string); ok {
		kept := make(map[string]string, len(parents))
		for child, parent := range parents {
			if selected[child] || selected[parent] {
				kept[child] = parent
			}
		}
		response["turn_parents"] = kept
	}
	if agents, ok := response["call_agents"].([]callAgentView); ok {
		kept := make([]callAgentView, 0, len(agents))
		for _, item := range agents {
			if calls[item.Team+"\x00"+item.Call] {
				kept = append(kept, item)
			}
		}
		response["call_agents"] = kept
	}
}

// dropOldestHeadTurn removes the oldest turn on the page with its events and
// reports whether there was one to drop. A turn's events are one seq range
// (turnPage.first..last), which is what makes the split exact.
func dropOldestHeadTurn(response map[string]any) bool {
	turns := headTurns(response)
	if len(turns) == 0 {
		return false
	}
	dropped := turns[0]
	kept := turns[1:]
	response["turns"] = kept
	events, _ := response["events"].([]eventView)
	keptEvents := make([]eventView, 0, len(events))
	for _, event := range events {
		if event.Seq >= dropped.FirstSeq && event.Seq <= dropped.LastSeq {
			continue
		}
		keptEvents = append(keptEvents, event)
	}
	response["events"] = keptEvents
	if usage, ok := response["turn_usage"].(map[string]any); ok {
		alive := make(map[string]bool, len(kept)+len(keptEvents))
		for _, turn := range kept {
			alive[turn.ID] = true
		}
		for _, event := range keptEvents {
			if event.FlowTurnID != "" {
				alive[event.FlowTurnID] = true
			}
		}
		for id := range usage {
			if !alive[id] {
				delete(usage, id)
			}
		}
	}
	if page, ok := response["page"].(map[string]any); ok {
		oldest := int64(0)
		if len(kept) > 0 {
			oldest = kept[0].FirstSeq
		}
		page["oldest_first_seq"] = oldest
		page["has_more_before"] = true
	}
	narrowHeadLinks(response)
	return true
}

// headRow is the row the list and the workspace stream would show for this
// session, built through the same sessionRows path so the three cannot drift.
func (h *Handler) headRow(r *http.Request, sessionID string) *sessionRow {
	session, ok := sessionlist.ReadOne(h.files, sessionlist.SessionsDir, sessionID)
	if !ok {
		return nil
	}
	rows := h.sessionRows(r.Context(), []sessionlist.Session{session})
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

// headRecovery is the recovery answer for the open session: whether this
// process is running it and the executions a previous run left unfinished.
// The entries carry the targets the continue control resumes, so they travel
// with the first screen instead of a second request.
func (h *Handler) headRecovery(r *http.Request, sessionID string) (bool, []types.InterruptedExecution) {
	recovery, ok := h.runtime.(types.RecoveryRuntime)
	if !ok {
		return false, nil
	}
	status, err := recovery.RecoveryStatus(r.Context(), sessionID)
	if err != nil {
		return false, nil
	}
	return status.Running, status.Interrupted
}

// headTopology answers the topology snapshot for the first screen. ok=false
// means topology is unavailable (a runtime without TopologyRuntime, or a read
// failure): the first screen still answers and the board falls back to the
// event-derived view.
func (h *Handler) headTopology(r *http.Request, sessionID string, facts *eval.SessionFacts, thread *taskThread) (types.FlowTopology, bool) {
	runtime, ok := h.runtime.(types.TopologyRuntime)
	if !ok {
		return types.FlowTopology{}, false
	}
	topology, err := runtime.Topology(r.Context(), sessionID)
	if err != nil {
		return types.FlowTopology{}, false
	}
	if thread != nil {
		topology = taskTopology(facts, thread, topology)
	}
	return topology, true
}
