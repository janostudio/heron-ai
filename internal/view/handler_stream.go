package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (h *Handler) HandleStream(w http.ResponseWriter, r *http.Request) {
	if h.sessions == nil {
		http.Error(w, "SessionWriter is not configured", http.StatusServiceUnavailable)
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.serviceCtx != nil {
		stopOnExit := context.AfterFunc(h.serviceCtx, cancel)
		defer stopOnExit()
	}
	lastID := int64(0)
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		_, _ = fmt.Sscanf(value, "%d", &lastID)
	}

	// follow keeps the stream open after a turn ends. A caller that wants to
	// see the turns this session starts on its own — a scheduled wake-up — has
	// no request in flight to subscribe with, so without this the stream would
	// close before the wake-up ever fired. Without the parameter the old
	// behaviour is unchanged: one turn's events, then close.
	follow := r.URL.Query().Get("follow") == "1"

	events, err := h.sessions.Subscribe(streamCtx, sessionID, lastID)
	if err != nil {
		writeReadError(w, about("session", sessionID, err), "event stream for session "+strconv.Quote(sessionID))
		return
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// A followed stream never ends on a turn boundary, so it also has to keep
	// the connection warm: an idle connection is what an intermediary closes,
	// and the wake-up this mode exists to deliver arrives during that idle gap.
	if follow {
		interval := h.streamHeartbeat
		if interval <= 0 {
			interval = streamHeartbeatInterval
		}
		followStream(streamCtx, writer, events, interval)
		return
	}
	// Replaying a session that already ended has to deliver its *latest* turn,
	// not stop at the first terminal event in the file: a subscriber that sees
	// turn one only will re-render an old answer and never notice the turn it
	// actually asked about. The boundary below says where the recorded history
	// ends and whether that end is already settled.
	replayEnd, replaySettled := h.streamReplayBoundary(streamCtx, sessionID)
	for event := range events {
		if err := writer.WriteSessionEvent(event); err != nil {
			return
		}
		if event.Seq <= replayEnd {
			// Still replaying what was already recorded. Only the end of the
			// history can finish the response, and only when it is settled.
			if event.Seq == replayEnd && replaySettled {
				return
			}
			continue
		}
		if turnStreamEnded(event) {
			return
		}
	}
}

// streamReplayBoundary reports the last sequence number a replay should deliver
// and whether the session's newest turn already closed.
//
// The turn-terminal event is not necessarily the newest record: finishTurn
// writes a session.updated after it so readers see the session state settle.
// A replay therefore ends at the latest turn-terminal event unless a newer turn
// has started after it and is still running.
func (h *Handler) streamReplayBoundary(ctx context.Context, sessionID string) (int64, bool) {
	replay, err := h.sessions.Replay(ctx, sessionID)
	if err != nil || replay == nil || len(replay.Events) == 0 {
		return 0, false
	}
	var lastEnded int64
	var lastStarted int64
	for _, event := range replay.Events {
		if event.Type == types.EventFlowTurnStarted {
			lastStarted = event.Seq
		}
		if turnStreamEnded(event) {
			lastEnded = event.Seq
		}
	}
	if lastEnded > 0 && lastEnded > lastStarted {
		return lastEnded, true
	}
	return replay.LastSeq, false
}

// turnStreamEnded reports whether this event is the last one a non-following
// subscriber needs.
//
// "Terminal" here means terminal for the turn, not for the session. An
// interactive turn ends waiting_input, so a subscriber that only stops on
// completed holds the connection open for ever: the client has to decide when
// to stop reading on its own, and every ordinary question leaks a connection
// until something upstream times it out.
//
// An intermediate turn is the exception. It also ends waiting_input, but it is a
// progress report and the conclusion it reports on has not been produced yet;
// closing there hands the client the handoff and drops the answer.
func turnStreamEnded(event storage.SessionEvent) bool {
	if event.Type != types.EventFlowTurnEnded {
		return false
	}
	awaiting, _ := event.Payload["awaiting"].(string)
	if awaiting == string(types.AwaitingUser) {
		// Waiting for the user ends the stream unless the turn is only a
		// progress report: then the answer is still coming from downstream.
		intermediate, _ := event.Payload["intermediate"].(bool)
		return !intermediate
	}
	return true
}

// streamHeartbeatInterval bounds how long a followed stream stays silent.
//
// A followed stream can legitimately idle for minutes between turns, and an
// intermediary that treats an idle connection as dead will close it. A comment
// frame is the only SSE frame clients are required to ignore, so it keeps the
// connection warm without adding an event type every consumer must filter.
const streamHeartbeatInterval = 15 * time.Second

// followStream serves a stream that outlives the current turn.
func followStream(ctx context.Context, writer *SSEWriter, events <-chan storage.SessionEvent, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := writer.WriteComment("ping"); err != nil {
				return
			}
		case event, ok := <-events:
			if !ok {
				return
			}
			if err := writer.WriteSessionEvent(event); err != nil {
				return
			}
		}
	}
}

// wakeupStatsProvider is implemented by a runtime that owns scheduled
// wake-ups. It is an optional interface so the handler keeps working with any
// FlowRuntime, including the fakes used in tests.
type wakeupStatsProvider interface {
	WakeupStats(ctx context.Context) (pending int, sessions int)
}

// healthResponse is what an embedding client probes before it starts sending
// work: a process that is up but has no runtime is not ready.
type healthResponse struct {
	Ready          bool    `json:"ready"`
	Version        string  `json:"version"`
	Commit         string  `json:"commit"`
	PendingWakeups int     `json:"pending_wakeups"`
	SessionsLoaded int     `json:"sessions_loaded"`
	CronLeader     bool    `json:"cron_leader"`
	CronNext       *string `json:"cron_next"`
}

// HandleHealth reports readiness and how many wake-ups are waiting. The counts
// are what an operator needs to answer "did the engine remember my timers
// across the restart" without reading the event logs.
func (h *Handler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	response := healthResponse{
		Ready:   h.runtime != nil,
		Version: h.build.Version,
		Commit:  h.build.Commit,
	}
	if provider, ok := h.runtime.(wakeupStatsProvider); ok {
		response.PendingWakeups, response.SessionsLoaded = provider.WakeupStats(r.Context())
	}
	response.CronLeader, response.CronNext = h.cronHealth()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}
