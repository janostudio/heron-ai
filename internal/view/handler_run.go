package view

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (h *Handler) HandleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.HandleSessionList(w, r)
		return
	}
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}

	// UseNumber keeps an event payload's numbers as the literal the caller sent:
	// decoding them to float64 would print 1234567890 as 1.23456789e+09 in a
	// filter comparison or a dispatch value.
	var req flowInputRequest
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&req); err != nil {
		// An empty body asks for a blank session rather than reporting a bad
		// request: the "new session" button sends `{}`, and a client that opens
		// the conversation first sends nothing at all.
		if !errors.Is(err, io.EOF) {
			writeDecodeError(w, err)
			return
		}
	}
	if req.Input == "" {
		req.Input = req.Message
	}
	// Origin/trigger are checked before the empty-input shortcut: a bad origin
	// is the caller's mistake and must be reported even when the body carries
	// nothing else.
	origin, trigger, err := requestOrigin(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// An external event is a delivery, not a message: match it and claim its key
	// before any session exists, so an unmatched event (even one that carries no
	// input) does not open an empty session and lose its events.
	if isExternalOrigin(origin) {
		h.handleEventRun(w, r, req, origin, trigger)
		return
	}
	// Another turn on an existing session belongs to POST /api/sessions/{id}/turns.
	// A caller that still names a session here is told so rather than silently
	// handed a new one.
	if strings.TrimSpace(req.FlowSessionID) != "" ||
		strings.TrimSpace(r.URL.Query().Get("flow_session_id")) != "" ||
		strings.TrimSpace(r.URL.Query().Get("session_id")) != "" {
		http.Error(w, "to continue an existing session, POST /api/sessions/{id}/turns", http.StatusBadRequest)
		return
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// No session to continue and nothing to say yet: open an empty conversation.
	// The page navigates into it and the user types there, instead of waiting on
	// a form for a first turn that may take minutes to come back.
	// Input is compared without trimming on purpose: `{}` means "just open a
	// session", while `{"input":"   "}` is a caller that sent whitespace by
	// mistake and deserves the 400 below.
	if req.Input == "" && len(blocks) == 0 {
		if creator, ok := h.runtime.(types.SessionCreator); ok {
			var session types.FlowSession
			var createErr error
			if source := sessionSource(req.Source); source != "" {
				if withSource, ok := h.runtime.(types.SessionCreatorWithSource); ok {
					session, createErr = withSource.CreateSessionWithSource(r.Context(), req.FlowID, source, "")
				} else {
					session, createErr = creator.CreateSession(r.Context(), req.FlowID)
				}
			} else {
				session, createErr = creator.CreateSession(r.Context(), req.FlowID)
			}
			if createErr != nil {
				writeRuntimeError(w, about("flow", req.FlowID, createErr))
				return
			}
			writeJSON(w, types.FlowTurnResult{Session: session})
			return
		}
	}
	if strings.TrimSpace(req.Input) == "" {
		if len(blocks) == 0 {
			http.Error(w, "input, message, content, or attachments is required", http.StatusBadRequest)
			return
		}
		req.Input = contentBlockText(blocks)
	}
	var result types.FlowTurnResult
	in := types.UserInput{
		Text: req.Input, Blocks: blocks, Team: req.Team, TaskKey: req.TaskKey,
		NewInstance: req.NewInstance, Origin: origin, Trigger: trigger,
	}
	switch {
	case h.aimsAtTeam(in) || isExternalOrigin(in.Origin):
		// A targeted message needs a session to be aimed inside. Creating one
		// and then running the turn keeps the target meaningful; Start has no
		// way to express it.
		var session types.FlowSession
		if creator, ok := h.runtime.(types.SessionCreator); ok {
			session, err = creator.CreateSession(r.Context(), req.FlowID)
		} else {
			err = errTeamTargetUnsupported
		}
		if err == nil {
			result, err = h.runInput(r.Context(), session.ID, in)
		}
	default:
		result, err = h.runtime.Start(r.Context(), types.StartFlowRequest{
			FlowID: req.FlowID, Input: req.Input, ContextBlocks: blocks,
		})
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

// HandleTurns serves POST /api/sessions/{id}/turns: one turn of one session.
//
// By default it accepts the message and answers 202 without waiting for the
// turn; the turn's events arrive on the session stream. ?wait=1 runs the turn
// inside the request and answers with its result, for callers with no stream
// to read. The wait parameter only changes when the answer is sent, never
// whether the turn is accepted.
func (h *Handler) HandleTurns(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}
	wait := r.URL.Query().Get("wait") == "1"
	var req flowInputRequest
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.Input == "" {
		req.Input = req.Message
	}
	origin, trigger, err := requestOrigin(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var submitter types.AsyncFlowRuntime
	if !wait && !isExternalOrigin(origin) {
		var ok bool
		submitter, ok = h.runtime.(types.AsyncFlowRuntime)
		if !ok {
			http.Error(w, "runtime does not support asynchronous input", http.StatusNotImplemented)
			return
		}
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Input) == "" && len(blocks) == 0 {
		http.Error(w, "input, message, content, or attachments is required", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		req.Input = contentBlockText(blocks)
	}
	if replyKey := strings.TrimSpace(req.ReplyTaskKey); replyKey != "" &&
		strings.TrimSpace(req.Team) == "" && strings.TrimSpace(req.TaskKey) == "" && !req.NewInstance {
		block, status, blockErr := h.replyTaskBlock(r.Context(), sessionID, replyKey)
		if blockErr != nil {
			http.Error(w, blockErr.Error(), status)
			return
		}
		blocks = append(blocks, block)
	}
	in := types.UserInput{
		Text: req.Input, Blocks: blocks, Team: req.Team, TaskKey: req.TaskKey,
		NewInstance: req.NewInstance, Origin: origin, Trigger: trigger,
	}
	if wait {
		result, err := h.runInput(r.Context(), sessionID, in)
		if err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		writeJSON(w, result)
		return
	}
	targeted, targetedOK := h.runtime.(types.TargetedFlowRuntime)
	var result types.FlowTurnResult
	if isExternalOrigin(in.Origin) {
		if events, ok := h.runtime.(types.EventFlowRuntime); ok {
			result, err = events.EnqueueEvent(r.Context(), sessionID, in, true)
		} else {
			err = errEventUnsupported
		}
	} else if targetedOK {
		result, err = targeted.SubmitUserInput(r.Context(), sessionID, in)
	} else if strings.TrimSpace(in.Team) != "" {
		err = errTeamTargetUnsupported
	} else {
		result, err = submitter.SubmitInput(r.Context(), sessionID, req.Input, blocks)
	}
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	// 202 states what happened: the message was taken. It does not promise the
	// turn will succeed — that, and the answer itself, arrive on the stream.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"session_id": result.Session.ID,
		"status":     "accepted",
		"queued":     result.Queued,
		// steered says the running turn already has the message; queued without
		// it means the next turn will. The distinction is the whole wait, so the
		// client needs both and the text to show with them.
		"steered":   result.Steered,
		"duplicate": result.Duplicate,
		"reply":     result.Reply,
	})
}

func (h *Handler) HandleStatus(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		session, err := h.runtime.Status(r.Context(), sessionID)
		if err != nil {
			writeReadError(w, about("session", sessionID, err), "session "+strconv.Quote(sessionID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(session)
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

// HandleTopology returns the Flow's configured Teams and their execution state
// in the session named by the path.
//
// It answers a different question from the event stream: the stream only knows
// what ran, so a status board built from it cannot show Teams that have not
// started. This endpoint carries the graph itself, which makes "nothing is
// running now" readable without losing the shape of the Flow.
func (h *Handler) HandleTopology(w http.ResponseWriter, r *http.Request) {
	runtime, ok := h.runtime.(types.TopologyRuntime)
	if !ok {
		http.Error(w, "topology is not supported by this runtime", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	taskKey, taskErr := taskKeyFromQuery(r.URL.Query())
	if taskErr != nil {
		http.Error(w, taskErr.Error(), http.StatusBadRequest)
		return
	}
	topology, err := runtime.Topology(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("topology", sessionID, err), "flow topology")
		return
	}
	if taskKey != "" {
		if h.sessions == nil || h.files == nil {
			http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
			return
		}
		facts, factsErr := h.sessionFacts(r.Context(), sessionID)
		if factsErr != nil {
			if errors.Is(factsErr, storage.ErrNotFound) {
				http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
				return
			}
			writeReadError(w, about("session", sessionID, factsErr), "task topology for session "+strconv.Quote(sessionID))
			return
		}
		thread := buildTaskThreads(facts)[taskKey]
		if thread == nil {
			http.Error(w, "task "+strconv.Quote(taskKey)+" not found in session "+strconv.Quote(sessionID), http.StatusNotFound)
			return
		}
		topology = taskTopology(facts, thread, topology)
	}
	writeJSON(w, topology)
}

// HandleResult returns the durable current FlowSession state. It is a small
// polling endpoint used by machine transports after a waiting Tool/approval
// wake-up; the full turn result is returned by POST /api/sessions/{id}/turns or
// POST /api/sessions/{id}/approvals.
func (h *Handler) HandleResult(w http.ResponseWriter, r *http.Request) {
	if h.runtime == nil {
		http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	session, err := h.runtime.Status(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, types.FlowTurnResult{Session: session})
}
