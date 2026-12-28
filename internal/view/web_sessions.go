package view

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
	// Interrupted says a previous run left an execution unfinished in this
	// session; it is the row-sized answer of the recovery status endpoint. The
	// sidebar reads it instead of probing /recovery per row.
	Interrupted bool `json:"interrupted,omitempty"`
	// RecoveryCount is how many executions are unfinished (Interrupted is its>0 form).
	RecoveryCount int `json:"recovery_count,omitempty"`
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

// sessionRecoveryRuntime answers the batch recovery question for a whole list
// in one pass: whether each session is running and whether a previous run left
// an execution unfinished. It is the shared contract the flow runtime
// implements, aliased so the two cannot drift apart.
type sessionRecoveryRuntime = types.RecoveryFlagRuntime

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
	// The recovery fold runs over the same session set, in one batch: the list
	// row carries the interrupted flag so the sidebar no longer asks /recovery
	// per row. A runtime without the batch form leaves the flags zero.
	var recoverySet map[string]types.RecoveryFlag
	if batch, ok := h.runtime.(sessionRecoveryRuntime); ok {
		recoverySet = batch.RecoveryFlags(ctx, busyIDs)
	}
	// No batch recovery from the runtime: the derived session_state rows answer
	// the interrupted flag from the same fold, read (and refreshed if stale) in
	// one index pass for the whole list.
	var derivedStates map[string]sessionlist.SessionStateRow
	if recoverySet == nil {
		derivedStates = sessionlist.SessionStatesFor(h.files, busyIDs)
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
		flag := recoverySet[session.ID]
		if recoverySet == nil && !session.Archived {
			if derived, ok := derivedStates[session.ID]; ok && derived.Interrupted {
				flag = types.RecoveryFlag{Interrupted: true, Count: derived.RecoveryCount}
			}
		}
		rows = append(rows, sessionRow{
			ID:            session.ID,
			Title:         session.Title,
			Turns:         session.Turns,
			Tokens:        session.Tokens,
			State:         string(state),
			UpdatedAt:     session.UpdatedAt,
			Source:        session.Source,
			SourceRef:     session.SourceRef,
			Archived:      session.Archived,
			LatestSeq:     session.LatestSeq,
			Interrupted:   flag.Interrupted,
			RecoveryCount: flag.Count,
		})
	}
	return rows
}

// sessionStateRow is the compact row the state poll and the workspace stream
// carry: what a row's state, cursor and counters say, without the title and
// source labels that only the first list load needs.
type sessionStateRow struct {
	ID            string    `json:"id"`
	State         string    `json:"state"`
	LatestSeq     int64     `json:"latest_seq,omitempty"`
	Turns         int       `json:"turns"`
	Tokens        int64     `json:"tokens"`
	UpdatedAt     time.Time `json:"updated_at"`
	Interrupted   bool      `json:"interrupted,omitempty"`
	RecoveryCount int       `json:"recovery_count,omitempty"`
}

func compactSessionRow(row sessionRow) sessionStateRow {
	return sessionStateRow{
		ID:            row.ID,
		State:         row.State,
		LatestSeq:     row.LatestSeq,
		Turns:         row.Turns,
		Tokens:        row.Tokens,
		UpdatedAt:     row.UpdatedAt,
		Interrupted:   row.Interrupted,
		RecoveryCount: row.RecoveryCount,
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
