package view

import (
	"context"
	"net/http"
	"time"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
)

/* How long a burst of appended events may collapse into one answer. A turn
 * writes several events in a row; recomputing the affected rows once per burst
 * is what keeps the stream cheaper than the poll it replaces. */
const sessionStreamBatchDelay = 200 * time.Millisecond

// sessionStreamMessage is one frame of the workspace stream. A snapshot is the
// whole active list; an update carries only the rows whose content moved.
// ArchivedCount is present on a snapshot: it comes from the list scan, which an
// update (driven by appended events) does not perform.
type sessionStreamMessage struct {
	Type          string       `json:"type"`
	Sessions      []sessionRow `json:"sessions"`
	ArchivedCount *int         `json:"archived_count,omitempty"`
}

// HandleSessionStream pushes workspace-level row changes as Server-Sent
// Events.
//
// It answers the question a polling sidebar used to ask on a timer: which
// session's row changed? A snapshot goes out on connect; after that only rows
// whose content differs from the last one sent are emitted, coalesced per
// burst of appended events. A client that reconnects always starts from a new
// snapshot, so the stream needs no cursor.
//
// The state of each row is resolved through the same code the list uses, which
// is what keeps the pushed state and a fetched list from disagreeing.
func (h *Handler) HandleSessionStream(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		http.Error(w, "session store is not configured", http.StatusServiceUnavailable)
		return
	}
	feed, ok := h.sessions.(storage.SessionEventFeed)
	if !ok {
		http.Error(w, "session store does not publish workspace events", http.StatusNotImplemented)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.serviceCtx != nil {
		stopOnExit := context.AfterFunc(h.serviceCtx, cancel)
		defer stopOnExit()
	}
	events, err := feed.SubscribeAll(ctx)
	if err != nil {
		writeReadError(w, about("session", "", err), "workspace session events")
		return
	}
	rows, archived, err := h.activeSessionSummary(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	interval := h.streamHeartbeat
	if interval <= 0 {
		interval = streamHeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	if err := writer.WritePayload(sessionStreamMessage{
		Type: "snapshot", Sessions: rows, ArchivedCount: &archived,
	}); err != nil {
		return
	}
	sent := make(map[string]sessionRow, len(rows))
	for _, row := range rows {
		sent[row.ID] = row
	}

	dirty := make(map[string]bool)
	var batchTimer *time.Timer
	var batchC <-chan time.Time
	defer func() {
		if batchTimer != nil {
			batchTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := writer.WriteComment("ping"); err != nil {
				return
			}
		case envelope, ok := <-events:
			if !ok {
				return
			}
			dirty[envelope.SessionID] = true
			if batchTimer == nil {
				batchTimer = time.NewTimer(sessionStreamBatchDelay)
				batchC = batchTimer.C
			}
		case <-batchC:
			batchTimer = nil
			batchC = nil
			changed := h.changedSessionRows(ctx, dirty, sent)
			dirty = make(map[string]bool)
			if len(changed) == 0 {
				continue
			}
			if err := writer.WritePayload(sessionStreamMessage{
				Type: "update", Sessions: changed,
			}); err != nil {
				return
			}
		}
	}
}

// changedSessionRows recomputes the rows for dirty sessions and returns the
// ones whose content moved since the last answer, updating sent in place.
func (h *Handler) changedSessionRows(ctx context.Context, dirty map[string]bool, sent map[string]sessionRow) []sessionRow {
	changed := make([]sessionRow, 0, len(dirty))
	for id := range dirty {
		session, ok := sessionlist.ReadOne(h.files, sessionlist.SessionsDir, id)
		if !ok {
			continue
		}
		rows := h.sessionRows(ctx, []sessionlist.Session{session})
		if len(rows) == 0 {
			continue
		}
		row := rows[0]
		if prev, seen := sent[id]; seen && sameSessionRow(prev, row) {
			continue
		}
		sent[id] = row
		changed = append(changed, row)
	}
	return changed
}

// sameSessionRow reports whether two rows would render identically. Time is
// compared by instant, because two reads of the same event can carry different
// locations for the same moment.
func sameSessionRow(a, b sessionRow) bool {
	return a.ID == b.ID &&
		a.Title == b.Title &&
		a.Turns == b.Turns &&
		a.Tokens == b.Tokens &&
		a.State == b.State &&
		a.UpdatedAt.Equal(b.UpdatedAt) &&
		a.Source == b.Source &&
		a.SourceRef == b.SourceRef &&
		a.Archived == b.Archived &&
		a.LatestSeq == b.LatestSeq &&
		a.Interrupted == b.Interrupted &&
		a.RecoveryCount == b.RecoveryCount
}
