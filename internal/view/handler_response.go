package view

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/media"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// writeRuntimeError maps a runtime failure to the status code a client acts on.
// The distinction that matters is "the thing you named does not exist" versus
// "the request you sent is wrong": a 400 on an expired session teaches the
// client to fix its request, so it retries a session that is gone instead of
// starting a new one.
func writeRuntimeError(w http.ResponseWriter, err error) {
	if isNotFound(err) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	/* A state refusal is not a request-shape error: there is no field the
	 * caller can repair, it has to recover or undo an earlier turn first.
	 * Answering 400 made every such refusal indistinguishable from a typo,
	 * and the browser had nothing to show but the number. */
	if errors.Is(err, types.ErrReplayBlocked) || errors.Is(err, types.ErrUnfinishedExecution) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// writeReadError answers a failed read.
//
// A read names its subject and asks for it; there is no request shape the caller
// can repair. So "not found" is the one answer it can act on and everything else
// is ours: reporting an unreadable state file as 404 tells the client the session
// is gone, and it drops work that a retry would have found. The 5xx body carries
// the reason so an operator can act on it, but never a stack.
func writeReadError(w http.ResponseWriter, err error, subject string) {
	if isNotFound(err) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.Error(w, "internal error reading "+subject+": "+err.Error(), http.StatusInternalServerError)
}

// writeDecodeError answers a body that could not be read as JSON.
//
// Almost every decode failure is the request's fault. The exception is the
// server's own cap: a body over the limit arrives here as *http.MaxBytesError,
// and answering 400 would tell the client its JSON was malformed when the real
// answer is "send less".
func writeDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, fmt.Sprintf("request body exceeds the %d byte limit", tooLarge.Limit), http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// resourceError names what a failure was about.
//
// "file not found" alone leaves a client with several ids in flight unable to
// tell which one to drop, and leaves a human reading the body unable to tell
// what the engine looked for. The id is quoted because it comes from the
// request: quoting escapes anything that would otherwise corrupt the body.
type resourceError struct {
	resource string
	id       string
	err      error
}

func (e *resourceError) Error() string {
	return e.resource + " " + strconv.Quote(e.id) + ": " + e.err.Error()
}

func (e *resourceError) Unwrap() error { return e.err }

// about names the resource a failure belongs to. A failure that already names
// one is left alone: wrapping it twice would print the id twice.
func about(resource, id string, err error) error {
	if err == nil {
		return nil
	}
	var named *resourceError
	if errors.As(err, &named) {
		return err
	}
	return &resourceError{resource: resource, id: id, err: err}
}

// isNotFound reports whether the failure means "no such session/task/approval".
// Storage reports it as storage.ErrNotFound; a few call sites wrap the
// workspace's own sentinel instead.
func isNotFound(err error) bool {
	return errors.Is(err, storage.ErrNotFound) ||
		errors.Is(err, workspace.ErrFileNotFound) ||
		errors.Is(err, agent.ErrToolTaskNotFound)
}

func requestContextBlocks(req flowInputRequest) ([]types.ContextBlock, error) {
	var text string
	var parts []types.ContentPart
	if len(req.Content) > 0 {
		parsedText, parsedParts, err := media.ParseMessageContent(req.Content)
		if err != nil {
			return nil, err
		}
		text = parsedText
		parts = append(parts, parsedParts...)
	}
	if len(req.Attachments) > 0 {
		for _, attachment := range req.Attachments {
			if strings.TrimSpace(attachment.SourceType) == "" {
				if attachment.DataBase64 != "" {
					attachment.SourceType = "base64"
				} else if attachment.Path != "" {
					attachment.SourceType = "path"
				} else if attachment.URL != "" {
					attachment.SourceType = "url"
				}
			}
			kind := attachment.Kind
			if kind == "" {
				kind = "file"
			}
			parts = append(parts, types.ContentPart{Type: kind, Media: &attachment})
		}
	}
	if strings.TrimSpace(text) == "" && len(parts) == 0 {
		return nil, nil
	}
	// The agent reads its input text from this block, not from the `input` field
	// beside it. A request that carries only attachments has no text of its own,
	// so without this the words that came with the picture are dropped and the
	// turn runs on an empty message.
	if strings.TrimSpace(text) == "" {
		text = strings.TrimSpace(req.Input)
		if text == "" {
			text = strings.TrimSpace(req.Message)
		}
	}
	return []types.ContextBlock{{
		Kind: "input", Text: text, Parts: parts, Source: "http",
		Stability: "dynamic", Priority: 80, Compressible: true,
	}}, nil
}

// replyTaskBlock builds the hidden context a message written from a task view
// carries. The message still targets the Flow's entry Team; the block names
// the task it replies to, and the prompt renders it inside a
// <system-reminder>, so the reader's transcript shows only their own words.
func (h *Handler) replyTaskBlock(ctx context.Context, sessionID, taskKey string) (types.ContextBlock, int, error) {
	if len(taskKey) > 200 || strings.ContainsAny(taskKey, "\x00\r\n") {
		return types.ContextBlock{}, http.StatusBadRequest, errors.New("reply_task_key is not a valid task key")
	}
	if h.sessions == nil || h.files == nil {
		return types.ContextBlock{}, http.StatusServiceUnavailable, errors.New("session store is not configured")
	}
	facts, err := h.sessionFacts(ctx, sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return types.ContextBlock{}, http.StatusNotFound, errors.New("session " + strconv.Quote(sessionID) + " not found")
		}
		return types.ContextBlock{}, http.StatusInternalServerError, err
	}
	thread := buildTaskThreads(facts)[taskKey]
	if thread == nil {
		return types.ContextBlock{}, http.StatusNotFound, errors.New("task " + strconv.Quote(taskKey) + " not found in session " + strconv.Quote(sessionID))
	}
	team := thread.team
	if team == "" && len(thread.teams) > 0 {
		team = thread.teams[0]
	}
	var text strings.Builder
	text.WriteString("用户这条消息是在回复任务 task_key=")
	text.WriteString(thread.key)
	if team != "" {
		text.WriteString("（team=" + team + "）")
	}
	if thread.title != "" {
		text.WriteString("，任务标题：" + thread.title)
	}
	text.WriteString("。如果需要在原任务上继续处理，请用 Team 工具（")
	if team != "" {
		text.WriteString("subagent_type=\"" + team + "\"，")
	}
	text.WriteString("continue_of=\"" + thread.key + "\"）把消息交回原实例（已关闭的会重开）；不需要继续时按入口流程处理。")
	return types.ContextBlock{
		ID:        thread.key,
		Kind:      types.ContextBlockReplyTask,
		Text:      text.String(),
		Source:    "session",
		Placement: types.ContextPlacementUser,
		Stability: types.ContextStabilityDynamic,
		Priority:  90,
	}, http.StatusOK, nil
}

func contentBlockText(blocks []types.ContextBlock) string {
	var parts []string
	for _, block := range blocks {
		if strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (h *Handler) HandleCancel(w http.ResponseWriter, r *http.Request) {
	if h.runtime != nil {
		sessionID := strings.TrimSpace(r.PathValue("id"))
		if sessionID == "" {
			http.Error(w, "session id is required", http.StatusBadRequest)
			return
		}
		if err := h.runtime.Cancel(r.Context(), sessionID); err != nil {
			writeRuntimeError(w, about("session", sessionID, err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":     "cancelled",
			"session_id": sessionID,
		})
		return
	}

	http.Error(w, "FlowRuntime is not configured", http.StatusServiceUnavailable)
}

func taskIDFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.PathValue("task_id"))
}

// HandleTaskStatus returns the durable state of one asynchronous Tool task.
func (h *Handler) HandleTaskStatus(w http.ResponseWriter, r *http.Request) {
	if h.tasks == nil {
		http.Error(w, "ToolTaskStore is not configured", http.StatusServiceUnavailable)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	task, err := h.tasks.Load(r.Context(), taskID)
	if err != nil {
		writeReadError(w, about("task", taskID, err), "task "+strconv.Quote(taskID))
		return
	}
	writeJSON(w, task)
}

// HandleTaskCancel requests cancellation and is idempotent for terminal
// tasks. The task runner owns the actual context cancellation.
func (h *Handler) HandleTaskCancel(w http.ResponseWriter, r *http.Request) {
	if h.cancel == nil {
		http.Error(w, "ToolTaskCanceller is not configured", http.StatusServiceUnavailable)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	if err := h.cancel.Cancel(r.Context(), taskID); err != nil {
		// Cancelling a task nobody dispatched is the same class of answer as
		// asking for a session that does not exist: the id is unknown, not the
		// request malformed. A client that sees 400 here fixes its request; a 404
		// tells it the work is already gone.
		writeRuntimeError(w, about("task", taskID, err))
		return
	}
	status := types.ToolTaskStatus(types.ToolTaskCancelled)
	if h.tasks != nil {
		if task, err := h.tasks.Load(r.Context(), taskID); err == nil {
			status = task.Status
		}
	}
	writeJSON(w, map[string]any{
		"task_id": taskID,
		"status":  status,
	})
}

// HandleTaskStream publishes the current task and subsequent durable
// progress/final-state updates as Server-Sent Events.
func (h *Handler) HandleTaskStream(w http.ResponseWriter, r *http.Request) {
	if h.tasks == nil {
		http.Error(w, "ToolTaskStore is not configured", http.StatusServiceUnavailable)
		return
	}
	subscriber, ok := h.tasks.(types.ToolTaskSubscriber)
	if !ok {
		http.Error(w, "ToolTaskStore does not support subscriptions", http.StatusNotImplemented)
		return
	}
	taskID := taskIDFromRequest(r)
	if taskID == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	events, err := subscriber.Subscribe(r.Context(), taskID)
	if err != nil {
		writeReadError(w, about("task", taskID, err), "event stream for task "+strconv.Quote(taskID))
		return
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// A durable task can sit in one state for minutes — a long command, a tool
	// waiting on a human — so an idle stream here is normal, not a sign the
	// task died. Without a heartbeat an intermediary closes it and the caller
	// never sees the terminal state it subscribed for.
	interval := h.streamHeartbeat
	if interval <= 0 {
		interval = streamHeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if err := writer.WriteComment("ping"); err != nil {
				return
			}
		case task, ok := <-events:
			if !ok {
				return
			}
			if err := writer.WriteTask(task); err != nil {
				return
			}
			if task.Status == types.ToolTaskCompleted ||
				task.Status == types.ToolTaskFailed ||
				task.Status == types.ToolTaskCancelled {
				return
			}
		}
	}
}
