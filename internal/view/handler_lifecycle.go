package view

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (h *Handler) HandleRecoveryStatus(w http.ResponseWriter, r *http.Request) {
	recovery, ok := h.runtime.(types.RecoveryRuntime)
	if !ok {
		http.Error(w, "RecoveryRuntime is not configured", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	status, err := recovery.RecoveryStatus(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "recovery status for session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, status)
}

// HandleTaskTree serves GET /api/sessions/{id}/tasks: the derived task forest
// of one session (isolated task nodes, parent/children, awaiting state).
func (h *Handler) HandleTaskTree(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("view") == "sidebar" {
		h.writeSidebarTasks(w, r, sessionID)
		return
	}
	tasks, ok := h.runtime.(types.TaskTreeRuntime)
	if !ok {
		http.Error(w, "TaskTreeRuntime is not configured", http.StatusNotImplemented)
		return
	}
	tree, err := tasks.TaskTree(r.Context(), sessionID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "task tree for session "+strconv.Quote(sessionID))
		return
	}
	writeJSON(w, tree)
}

func (h *Handler) HandleRecover(w http.ResponseWriter, r *http.Request) {
	recovery, ok := h.runtime.(types.RecoveryRuntime)
	if !ok {
		http.Error(w, "RecoveryRuntime is not configured", http.StatusNotImplemented)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	var req types.RecoveryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	result, err := recovery.Recover(r.Context(), sessionID, req)
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	writeJSON(w, result)
}

func (h *Handler) HandleResume(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		var req flowInputRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeDecodeError(w, err)
			return
		}
		if req.Input == "" {
			req.Input = req.Message
		}
		blocks, err := requestContextBlocks(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.Input) == "" {
			req.Input = contentBlockText(blocks)
		}
		var result types.FlowTurnResult
		if rich, ok := h.runtime.(types.RichFlowRuntime); ok {
			result, err = rich.ResumeWithContext(r.Context(), sessionID, req.Input, blocks)
		} else {
			result, err = h.runtime.Resume(r.Context(), sessionID, req.Input)
		}
		if err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

// HandleApproval resumes a durable Agent Tool approval. The optional
// interface keeps existing FlowRuntime implementations source-compatible.
func (h *Handler) HandleApproval(w http.ResponseWriter, r *http.Request) {
	runtime, ok := h.runtime.(types.ApprovalFlowRuntime)
	if !ok {
		http.Error(w, "approval resume is not configured", http.StatusNotImplemented)
		return
	}
	var req approvalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// The session comes from the path: the decision belongs to exactly one
	// session, and naming it here is what keeps an approval from landing on
	// whichever session the caller happened to hold.
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	requestID := req.RequestID
	if requestID == "" {
		requestID = req.ApprovalID
	}
	if strings.TrimSpace(requestID) == "" {
		http.Error(w, "approval_id is required", http.StatusBadRequest)
		return
	}
	req.RequestID = requestID
	if req.DecidedAt.IsZero() {
		req.DecidedAt = time.Now().UTC()
	}
	if req.Channel == "" {
		req.Channel = "http"
	}

	resume := func(ctx context.Context) (types.FlowTurnResult, error) {
		if auditable, ok := h.runtime.(types.AuditableApprovalFlowRuntime); ok {
			return auditable.ResumeApprovalWithResponse(ctx, sessionID, req.HITLResponse)
		}
		return runtime.ResumeApproval(ctx, sessionID, req.RequestID, req.Approved, req.Reason)
	}

	// A decision is an instruction, not a result: the turn it resumes can run for
	// minutes. Holding the request open for it is why the page said "approved"
	// only once the work was done, and why the request lasted as long as the turn
	// did. The web channel acknowledges at once and follows the turn on the event
	// stream it is already subscribed to; other callers keep the synchronous
	// answer they were written against.
	if req.Channel == "web" {
		go func() {
			if _, err := resume(context.Background()); err != nil {
				logging.Error("resume after approval", map[string]any{
					"flow_session_id": sessionID,
					"error":           err.Error(),
				})
			}
		}()
		writeJSON(w, map[string]any{"accepted": true, "session_id": sessionID})
		return
	}

	result, err := resume(r.Context())
	if err != nil {
		writeRuntimeError(w, about("session", sessionID, err))
		return
	}
	writeJSON(w, result)
}

// aimsAtTeam reports whether this message addresses a Team, either explicitly or
// in its text. The text half is why a first message can be aimed at all: Start
// has no target parameter, so the point where the session is created is also the
// only point where the two forms have to agree.
func (h *Handler) aimsAtTeam(in types.UserInput) bool {
	if strings.TrimSpace(in.Team) != "" {
		return true
	}
	_, _, ok := flowtarget.Cut(in.Text)
	return ok
}

// errTeamTargetUnsupported is returned when a client names a Team but the
// runtime in this build cannot start a turn there. Silently ignoring the field
// would answer with the entry Team and leave "@name" in the prompt.
var errTeamTargetUnsupported = errors.New("runtime does not support starting a turn at a named team")

// errEventUnsupported is returned when a client sends an external event but the
// runtime in this build cannot take one. Dropping the origin would run the event
// as if a person had asked.
var errEventUnsupported = errors.New("runtime does not support external events")

// isExternalOrigin reports whether an input asks for an external trigger.
func isExternalOrigin(origin string) bool {
	return origin == "event" || origin == "schedule"
}

// requestOrigin validates the origin/trigger pair a request carried. An unknown
// origin is a 400 rather than a fallback to "user": defaulting would silently
// lose who started the turn.
func requestOrigin(req flowInputRequest) (string, *types.TriggerInfo, error) {
	origin := strings.TrimSpace(req.Origin)
	if err := types.ValidateTrigger(origin, req.Trigger); err != nil {
		return "", nil, err
	}
	if err := types.ValidateEventTargeting(origin, req.Team, req.TaskKey, req.NewInstance); err != nil {
		return "", nil, err
	}
	return origin, req.Trigger, nil
}

// handleEventRun serves POST /api/sessions for an external event delivery. The
// session it needs is created only once the event is known to be matched and
// not already consumed; an unmatched or duplicate delivery answers with a
// FlowTurnResult whose session is empty and opens nothing.
func (h *Handler) handleEventRun(w http.ResponseWriter, r *http.Request, req flowInputRequest, origin string, trigger *types.TriggerInfo) {
	if strings.TrimSpace(req.FlowSessionID) != "" ||
		strings.TrimSpace(r.URL.Query().Get("flow_session_id")) != "" ||
		strings.TrimSpace(r.URL.Query().Get("session_id")) != "" {
		http.Error(w, "to continue an existing session, POST /api/sessions/{id}/turns", http.StatusBadRequest)
		return
	}
	if dedupe, ok := h.runtime.(types.EventDedupeRuntime); ok && trigger != nil {
		if seen, seenErr := dedupe.EventConsumed(r.Context(), trigger.Source, trigger.EventID); seenErr == nil && seen {
			writeJSON(w, types.FlowTurnResult{Duplicate: true})
			return
		}
	}
	if match, ok := h.runtime.(types.EventMatchRuntime); ok && trigger != nil {
		fire, matchErr := match.EventWouldFire(r.Context(), trigger)
		if matchErr == nil && !fire {
			writeJSON(w, types.FlowTurnResult{})
			return
		}
	}
	blocks, err := requestContextBlocks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	creator, ok := h.runtime.(types.SessionCreator)
	if !ok {
		http.Error(w, errTeamTargetUnsupported.Error(), http.StatusBadRequest)
		return
	}
	session, err := creator.CreateSession(r.Context(), req.FlowID)
	if err != nil {
		writeRuntimeError(w, about("flow", req.FlowID, err))
		return
	}
	text := req.Input
	if strings.TrimSpace(text) == "" && len(blocks) > 0 {
		text = contentBlockText(blocks)
	}
	result, err := h.runInput(r.Context(), session.ID, types.UserInput{
		Text: text, Blocks: blocks, Origin: origin, Trigger: trigger,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, result)
}

// runInput sends one message to the runtime, preferring the targeted entry
// point. Every HTTP input path goes through here so the three of them cannot
// disagree about what a team field means.
func (h *Handler) runInput(ctx context.Context, sessionID string, in types.UserInput) (types.FlowTurnResult, error) {
	if isExternalOrigin(in.Origin) {
		if events, ok := h.runtime.(types.EventFlowRuntime); ok {
			return events.EnqueueEvent(ctx, sessionID, in, false)
		}
		return types.FlowTurnResult{}, errEventUnsupported
	}
	if targeted, ok := h.runtime.(types.TargetedFlowRuntime); ok {
		return targeted.HandleUserInput(ctx, sessionID, in)
	}
	if strings.TrimSpace(in.Team) != "" {
		return types.FlowTurnResult{}, errTeamTargetUnsupported
	}
	if rich, ok := h.runtime.(types.RichFlowRuntime); ok {
		return rich.HandleInputWithContext(ctx, sessionID, in.Text, in.Blocks)
	}
	return h.runtime.HandleInput(ctx, sessionID, in.Text)
}

// feedback state lives with the handler: one report per window, and the rest of
// the window is answered with the issue that already exists.
