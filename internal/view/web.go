package view

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/trace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The page is embedded rather than served from disk: one binary, no asset
// directory to deploy, and no path from a request to the filesystem.
//
//go:embed webassets
var webAssets embed.FS

// SetFileStore wires the read-only history source the record view replays.
//
// It is a setter rather than a constructor argument because the handler is also
// built in tests and by callers that never serve the page; those keep working
// with a nil store and get a clear 503 instead of a panic.
func (h *Handler) SetFileStore(files storage.FileStore) { h.files = files }

// sessionRow is one entry of the session index. It mirrors sessionlist.Session
// but adds the runtime-only counts the page cannot derive from files alone.
type sessionRow struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Turns     int       `json:"turns"`
	Tokens    int64     `json:"tokens"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	// Source 说明这条会话由谁创建（"im:wecom:<instance>" 等），SourceRef 是
	// 来源侧的会话标识。两者都为空时不渲染标签。
	Source    string `json:"source,omitempty"`
	SourceRef string `json:"source_ref,omitempty"`
	Archived  bool   `json:"archived,omitempty"`
	// LatestSeq is where a new event starts. A sidebar that watches a session it
	// is not showing subscribes from here, so the stream carries what happens
	// next instead of the transcript it already has.
	LatestSeq int64 `json:"latest_seq,omitempty"`
}

// HandleSessionList returns the session index.
//
// It shares the /api/sessions path with HandleRun (which creates a session):
// the method decides. Splitting the path would give the page a different base
// from the machine API for no benefit.
//
// The default answer carries the active conversations and the count of
// archived ones; the archived rows are read when someone opens that section
// (`?archived=1`), since the archive is a place conversations go when nothing
// is waiting on them. `?include_archived=1` keeps the whole index in one
// response.
// sessionBusyRuntime is the optional runtime capability behind every session
// running check. A handler built on a runtime without it keeps the old
// event-fold answer.
type sessionBusyRuntime interface {
	SessionBusy(ctx context.Context, sessionID string) bool
}

// sessionBusySetRuntime answers the running question for a whole list in one
// pass, so a list of N sessions does not read the durable task store N times.
type sessionBusySetRuntime interface {
	BusySessions(ctx context.Context, sessionIDs []string) map[string]bool
}

func (h *Handler) HandleSessionList(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	sessions, err := sessionlist.List(h.files, sessionlist.SessionsDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	query := r.URL.Query()
	archivedOnly := query.Get("archived") == "1"
	includeArchived := archivedOnly || query.Get("include_archived") == "1"

	archivedCount := 0
	visible := make([]sessionlist.Session, 0, len(sessions))
	for _, session := range sessions {
		if session.Archived {
			archivedCount++
		}
		switch {
		case archivedOnly:
			if !session.Archived {
				continue
			}
		case includeArchived:
		default:
			if session.Archived {
				continue
			}
		}
		visible = append(visible, session)
	}
	rows := h.sessionRows(r.Context(), visible)
	writeJSON(w, map[string]any{"sessions": rows, "archived_count": archivedCount})
}

// sessionRows answers what each row shows: the index summary plus what the
// runtime is executing right now. The list, the compact state poll and the
// workspace stream all go through here, so they cannot report different
// states for the same session.
func (h *Handler) sessionRows(ctx context.Context, sessions []sessionlist.Session) []sessionRow {
	busyIDs := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if !session.Archived {
			busyIDs = append(busyIDs, session.ID)
		}
	}

	// The on-disk fold only sees what was written to the event log; a Team
	// running in this process is live before its next event lands. Ask the
	// runtime so every row uses the same running state as the session itself.
	// An archived conversation is never written to again, so its state stays
	// the one the index recorded and it is left out of the busy question.
	busy, _ := h.runtime.(sessionBusyRuntime)
	var busySet map[string]bool
	if batch, ok := h.runtime.(sessionBusySetRuntime); ok {
		busySet = batch.BusySessions(ctx, busyIDs)
	}
	rows := make([]sessionRow, 0, len(sessions))
	for _, session := range sessions {
		state := session.State
		// A turn interrupted by a restart never emits its terminal event, so the
		// stream alone says "running" forever. Only this process can say whether
		// anything is actually executing; a very recent event is still trusted so
		// the row does not flicker while a turn is being dispatched.
		if state == sessionlist.StateRunning && session.UpdatedAt.Before(processStartedAt) {
			state = sessionlist.StateDone
		}
		if !session.Archived && state != sessionlist.StateWaiting {
			var running bool
			switch {
			case busySet != nil:
				running = busySet[session.ID]
			case busy != nil:
				running = busy.SessionBusy(ctx, session.ID)
			}
			if running {
				state = sessionlist.StateRunning
			}
		}
		rows = append(rows, sessionRow{
			ID:        session.ID,
			Title:     session.Title,
			Turns:     session.Turns,
			Tokens:    session.Tokens,
			State:     string(state),
			UpdatedAt: session.UpdatedAt,
			Source:    session.Source,
			SourceRef: session.SourceRef,
			Archived:  session.Archived,
			LatestSeq: session.LatestSeq,
		})
	}
	return rows
}

// sessionStateRow is the compact row the state poll and the workspace stream
// carry: what a row's state, cursor and counters say, without the title and
// source labels that only the first list load needs.
type sessionStateRow struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	LatestSeq int64     `json:"latest_seq,omitempty"`
	Turns     int       `json:"turns"`
	Tokens    int64     `json:"tokens"`
	UpdatedAt time.Time `json:"updated_at"`
}

func compactSessionRow(row sessionRow) sessionStateRow {
	return sessionStateRow{
		ID:        row.ID,
		State:     row.State,
		LatestSeq: row.LatestSeq,
		Turns:     row.Turns,
		Tokens:    row.Tokens,
		UpdatedAt: row.UpdatedAt,
	}
}

// activeSessionSummary lists the sessions the default list shows and counts
// the archived ones without reading their rows.
func (h *Handler) activeSessionSummary(ctx context.Context) ([]sessionRow, int, error) {
	sessions, err := sessionlist.List(h.files, sessionlist.SessionsDir)
	if err != nil {
		return nil, 0, err
	}
	archived := 0
	active := make([]sessionlist.Session, 0, len(sessions))
	for _, session := range sessions {
		if session.Archived {
			archived++
			continue
		}
		active = append(active, session)
	}
	return h.sessionRows(ctx, active), archived, nil
}

// HandleSessionStates serves the compact subset a polling client needs once
// the list is drawn: row state, cursor and counters, without titles or source
// labels. A client asks for this instead of the whole index on every poll.
func (h *Handler) HandleSessionStates(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	rows, archivedCount, err := h.activeSessionSummary(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	states := make([]sessionStateRow, 0, len(rows))
	for _, row := range rows {
		states = append(states, compactSessionRow(row))
	}
	writeJSON(w, map[string]any{"sessions": states, "archived_count": archivedCount})
}

// sessionIDPattern is the shape the engine mints for a FlowSession id. It is
// enforced where an id becomes a path segment: the marker path is built from
// the request, and "../" in an id would address a directory outside the tree.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// HandlePatchSession serves PATCH /api/sessions/{id} and edits the session's
// own attributes: a title or the archive marker. Exactly one of the two is
// accepted per request.
func (h *Handler) HandlePatchSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !sessionIDPattern.MatchString(id) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	var req struct {
		Title    *string `json:"title"`
		Archived *bool   `json:"archived"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.Title == nil && req.Archived == nil {
		http.Error(w, "title or archived is required", http.StatusBadRequest)
		return
	}
	if req.Title != nil && req.Archived != nil {
		http.Error(w, "send title or archived, not both", http.StatusBadRequest)
		return
	}
	if req.Title != nil {
		h.renameSession(w, r, id, strings.TrimSpace(*req.Title))
		return
	}
	h.setSessionArchived(w, r, id, *req.Archived)
}

// setSessionArchived writes or removes the archive marker. Archiving writes a
// marker beside the transcript rather than an event: the session is unchanged
// and stays readable by URL, the page just stops listing it. Un-archiving
// removes the marker.
func (h *Handler) setSessionArchived(w http.ResponseWriter, r *http.Request, id string, archived bool) {
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	dir := sessionlist.SessionsDir + "/" + id
	// An already-archived conversation keeps its log compressed, so the plain
	// name is not the only place it can be found.
	flowPath := dir + "/flow.jsonl"
	if !h.files.Exists(flowPath) && !h.files.Exists(flowPath+storage.PackedSuffix) {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	marker := dir + "/" + sessionlist.ArchiveMarker
	if archived {
		if err := h.files.Write(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n")); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	} else if err := h.files.Delete(marker); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// The list serves archived sessions straight from its index, so the change
	// has to be written there too — otherwise the next list keeps reporting the
	// old state until something else touches the file.
	sessionlist.SetArchived(h.files, id, archived)
	// Archiving is the point where a conversation stops growing, so that is when
	// its logs are compressed: reading them costs one decompression, and writing
	// one is impossible by definition. Un-archiving restores them.
	for _, name := range []string{"flow.jsonl", "team.jsonl", "agent.jsonl"} {
		logPath := dir + "/" + name
		var err error
		if archived {
			err = storage.PackLayer(h.files, logPath)
		} else {
			err = storage.UnpackLayer(h.files, logPath)
		}
		if err != nil {
			logging.Error("pack archived session log", map[string]any{
				"session_id": id,
				"log":        name,
				"archived":   archived,
				"error":      err.Error(),
			})
		}
	}
	if archived {
		if h.cleanSession != nil {
			if err := h.cleanSession(context.Background(), id); err != nil {
				logging.Error("clean archived session artifacts", map[string]any{
					"session_id": id,
					"error":      err.Error(),
				})
			}
		} else if err := storage.RemoveSessionTmp(h.files, id); err != nil {
			logging.Error("remove session temporary", map[string]any{
				"session_id": id,
				"error":      err.Error(),
			})
		}
	}
	// Archiving writes a marker, not an event: tell workspace readers the row
	// moved so a list open in another tab stops showing it.
	if notifier, ok := h.sessions.(storage.SessionChangeNotifier); ok {
		notifier.NotifySessionChanged(id)
	}
	writeJSON(w, map[string]any{"session_id": id, "archived": archived})
}

// HandleRecall serves POST /api/sessions/{id}/recall with {"flow_turn_id",
// "recall_id", "reason"}.
//
// It takes back the latest user turn: the conversation is rebuilt without it, so
// the next turn's model call no longer contains it. What it does not do is undo
// side effects — files written, state saved and messages already delivered stay
// as they are.
func (h *Handler) HandleRecall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	recaller, ok := h.runtime.(types.FlowTurnRecaller)
	if !ok || h.runtime == nil {
		http.Error(w, "this runtime cannot recall a turn", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		FlowTurnID string `json:"flow_turn_id"`
		RecallID   string `json:"recall_id"`
		Reason     string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !sessionIDPattern.MatchString(id) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.FlowTurnID) == "" {
		http.Error(w, "flow_turn_id is required", http.StatusBadRequest)
		return
	}
	result, err := recaller.RecallTurn(r.Context(), id, types.FlowTurnRecallRequest{
		FlowTurnID: strings.TrimSpace(req.FlowTurnID),
		RecallID:   strings.TrimSpace(req.RecallID),
		Reason:     strings.TrimSpace(req.Reason),
		RecalledBy: "web",
	})
	if err != nil {
		writeRecallError(w, err)
		return
	}
	writeJSON(w, result)
}

// HandleCloseTask serves POST /api/sessions/{id}/tasks/{task_key}/close: a
// person soft-closes an isolated instance of their own session. The caller
// instance is the session itself, which is who dispatched it, so an instance a
// Team tool dispatched is not found here.
func (h *Handler) HandleCloseTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	closer, ok := h.runtime.(types.TaskCloser)
	if !ok {
		http.Error(w, "this runtime cannot close a task", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if !sessionIDPattern.MatchString(sessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	taskKey := strings.TrimSpace(r.PathValue("task_key"))
	if taskKey == "" {
		http.Error(w, "task_key is required", http.StatusBadRequest)
		return
	}
	task, err := closer.CloseTask(r.Context(), types.TaskCatalogSpec{
		FlowSessionID:       sessionID,
		CallerTeamSessionID: sessionID,
	}, taskKey)
	if err != nil {
		writeRuntimeError(w, about("task", taskKey, err))
		return
	}
	writeJSON(w, task)
}

// writeRecallError maps the runtime's refusals to status codes. They are
// distinct on purpose: "still running" tells the reader to stop the turn first,
// while "already folded into a summary" says this one cannot be taken back at
// all.
func writeRecallError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, types.ErrRecallSessionNotFound), errors.Is(err, types.ErrRecallTurnNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, types.ErrRecallNotUserTurn):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, types.ErrRecallNotLatest), errors.Is(err, types.ErrRecallRunning),
		errors.Is(err, types.ErrRecallPendingApproval), errors.Is(err, types.ErrRecallCompacted):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// eventView is one event as the page reads it.
//
// The payload is passed through unchanged. The page decides what to show; a
// relay that pre-digested events would keep losing the fields nobody thought
// to project (the same mistake the turn payload made with deliveries).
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
}

// maxPayloadBytes keeps one runaway tool output from turning the whole record
// into a multi-megabyte response. The page shows the cut honestly.
const maxPayloadBytes = 256 * 1024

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

	response := buildRecordResponse(facts, afterSeq, limit, withTree)
	if pageOptions.TurnsLimit > 0 {
		response = buildRecordPageResponse(facts, pageOptions, withTree)
	}
	if thread != nil {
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
		response["task"] = recordTaskViewOf(taskThreads, pageOptions.TaskKey)
	}
	// The record's session line is folded from events; ask the runtime for the
	// live answer so an idle-looking snapshot does not hide a running Team.
	if h.runtime != nil {
		if session, statusErr := h.runtime.Status(r.Context(), sessionID); statusErr == nil && session.Status != "" {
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
	causes, userTurns, origins := turnTreeMaps(facts)
	latest := int64(0)
	if n := len(facts.Events); n > 0 {
		latest = facts.Events[n-1].Seq
	}
	writeJSON(w, map[string]any{
		"session_id": facts.FlowSessionID,
		"nodes":      projectSessionNodes(facts, causes, userTurns, origins),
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
	taskKey := strings.TrimSpace(r.URL.Query().Get("task_key"))
	if len(taskKey) > 200 || strings.ContainsAny(taskKey, "\x00\r\n") {
		http.Error(w, "task_key is not a valid task key", http.StatusBadRequest)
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

	all, root := turnEvents(facts, turnID, agent.RecalledTurnIDs(facts.Events))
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
		events = append(events, projectEvent(event))
	}

	latest := int64(0)
	if n := len(all); n > 0 {
		latest = all[n-1].Seq
	}
	writeJSON(w, map[string]any{
		"turn_id":    turnID,
		"root_id":    root,
		"events":     events,
		"latest_seq": latest,
		"truncated":  truncated,
	})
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
func buildRecordResponse(facts *eval.SessionFacts, afterSeq int64, limit int, withTree bool) map[string]any {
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
		events = append(events, projectEvent(event))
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

func projectEvent(event storage.SessionEvent) eventView {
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
		Payload:       event.Payload,
	}
	if encoded, err := json.Marshal(event.Payload); err == nil && len(encoded) > maxPayloadBytes {
		view.Payload = map[string]any{
			"truncated": true,
			"bytes":     len(encoded),
			"keys":      payloadKeys(event.Payload),
		}
		view.Truncated = true
	}
	return view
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
func (h *Handler) HandleWebStatic(w http.ResponseWriter, r *http.Request) {
	switch {
	// Every page route serves the same document; the page routes itself from the
	// address bar. /config is one of those routes, so a reload on it must land on
	// the page rather than a 404.
	case r.URL.Path == "/" || r.URL.Path == "/config" || strings.HasPrefix(r.URL.Path, "/s/"):
		h.serveAsset(w, r, "index.html", "text/html; charset=utf-8")
	case strings.HasPrefix(r.URL.Path, "/static/"):
		name := strings.TrimPrefix(r.URL.Path, "/static/")
		cleaned := path.Clean("/" + name)
		if cleaned == "/" || strings.Contains(cleaned, "..") {
			http.NotFound(w, r)
			return
		}
		h.serveAsset(w, r, strings.TrimPrefix(cleaned, "/"), assetContentType(name))
	default:
		http.NotFound(w, r)
	}
}

func (h *Handler) serveAsset(w http.ResponseWriter, r *http.Request, name, contentType string) {
	file, err := webAssets.Open(path.Join("webassets", name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = file.Close() }()

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	if _, err := io.Copy(w, file); err != nil {
		// The client went away mid-response; nothing left to say.
		return
	}
}

func assetContentType(name string) string {
	switch path.Ext(name) {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".png":
		return "image/png"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json"
	default:
		return "application/octet-stream"
	}
}

// mediaRefPrefix is the only directory an attachment may be read from.
//
// The record tells the page what the user attached, but it can only offer a
// workspace path — which a browser cannot read. Without a way to fetch the bytes
// the transcript can show a file name and nothing else, and an image attachment
// looks like a sentence about an image.
const mediaRefPrefix = ".agents/data/uploads/"

// mediaRefPattern accepts the content-addressed names the media store writes.
// Anything else (a path, a name with a slash, a guess) is refused before it
// reaches the file store.
var mediaRefPattern = regexp.MustCompile(`^[0-9a-f]{32,64}$`)

// HandleMedia serves one stored attachment back to the viewer.
//
// The ref is restricted to the uploads directory and to a content-addressed
// name, so a request cannot walk out of it; the content type is detected from the
// bytes rather than trusted from the caller, and only real media is served —
// serving text/html from a user upload would turn an attachment into script on
// this origin.
func (h *Handler) HandleMedia(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		http.Error(w, "ref is required", http.StatusBadRequest)
		return
	}
	clean := path.Clean(ref)
	if !strings.HasPrefix(clean, mediaRefPrefix) || !mediaRefPattern.MatchString(path.Base(clean)) {
		http.Error(w, "ref is not a stored attachment", http.StatusBadRequest)
		return
	}
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	data, err := h.files.Read(clean)
	if err != nil {
		http.Error(w, "attachment "+strconv.Quote(path.Base(clean))+" not found", http.StatusNotFound)
		return
	}
	kind := http.DetectContentType(data)
	if !mediaContentAllowed(kind) {
		http.Error(w, "unsupported media type "+kind, http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

// mediaContentAllowed keeps the endpoint to media. Anything else (HTML, SVG as
// text/xml, plain text) is not something the transcript renders, and serving it
// would hand a caller a same-origin document.
func mediaContentAllowed(kind string) bool {
	return strings.HasPrefix(kind, "image/") ||
		strings.HasPrefix(kind, "audio/") ||
		strings.HasPrefix(kind, "video/")
}
