package view

import (
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// teamSessionInfo is the immutable part of a Team session: which Team it is an
// instance of, which task it belongs to, and who dispatched it.
//
// The stream repeats the session record every time an instance is activated, so
// the index keeps the first dispatch edge (who started this instance) and the
// highest dispatch count (how many times it ran). Status follows the last
// update.
type teamSessionInfo struct {
	ID               string
	TeamID           string
	Instance         int
	TaskKey          string
	Lifecycle        string
	DispatchCount    int
	DispatchedBy     string
	DispatchedByCall string
	Status           string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// indexTeamSessions folds the team_session records out of the event stream.
//
// A page needs to name the instance that produced each turn ("analyze #1"),
// which it cannot read off a turn id: the turn envelope carries the Team, not
// the instance. This index is that missing half.
func indexTeamSessions(events []storage.SessionEvent) map[string]*teamSessionInfo {
	index := make(map[string]*teamSessionInfo)
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
		default:
			continue
		}
		session, ok := event.Payload["team_session"].(map[string]any)
		if !ok {
			continue
		}
		id := stringField(session, "id")
		if id == "" {
			continue
		}
		info := index[id]
		if info == nil {
			info = &teamSessionInfo{ID: id, CreatedAt: event.CreatedAt}
			index[id] = info
		}
		if team := stringField(session, "team_id"); team != "" {
			info.TeamID = team
		}
		if instance := intField(session, "session_seq"); instance > 0 {
			info.Instance = instance
		}
		if taskKey := stringField(session, "task_key"); taskKey != "" {
			info.TaskKey = taskKey
		}
		if lifecycle := stringField(session, "lifecycle"); lifecycle != "" {
			info.Lifecycle = lifecycle
		}
		if count := intField(session, "dispatch_count"); count > info.DispatchCount {
			info.DispatchCount = count
		}
		// The first edge is the one that says who started the instance. A shared
		// Team activated again reports no dispatch at all, so a later empty value
		// must not erase the edge.
		if info.DispatchedBy == "" {
			if dispatched, ok := session["dispatched_by"].(map[string]any); ok {
				info.DispatchedBy = stringField(dispatched, "team_session_id")
				info.DispatchedByCall = stringField(dispatched, "call_id")
			}
		}
		if status := stringField(session, "status"); status != "" {
			info.Status = status
		}
		if event.CreatedAt.After(info.UpdatedAt) {
			info.UpdatedAt = event.CreatedAt
		}
	}
	return index
}

// turnSessionView is one Team session's part in a user-visible turn.
//
// A folded page sends no events for the turns inside the question, so the tree
// has to travel with the page instead of being derived by the client.
type turnSessionView struct {
	ID            string     `json:"id"`
	Team          string     `json:"team"`
	Instance      int        `json:"instance,omitempty"`
	TaskKey       string     `json:"task_key,omitempty"`
	Lifecycle     string     `json:"lifecycle,omitempty"`
	DispatchCount int        `json:"dispatch_count,omitempty"`
	DispatchedBy  string     `json:"dispatched_by,omitempty"`
	Status        string     `json:"status,omitempty"`
	Failed        bool       `json:"failed,omitempty"`
	FirstSeq      int64      `json:"first_seq"`
	LastSeq       int64      `json:"last_seq"`
	DurationMS    int64      `json:"duration_ms,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	ToolCalls     int        `json:"tool_calls,omitempty"`
	ToolFailures  int        `json:"tool_failures,omitempty"`
	Products      []string   `json:"products,omitempty"`
	// Verdict is the conclusion a report carries (a review's confirmed /
	// blocking count, a skeptic's high-severity count). It decides what the
	// reader does next, so it belongs on the row, not behind a click.
	Verdict string `json:"verdict,omitempty"`
	// Error is the first reason something failed. A row that says "failed" and
	// nothing else sends the reader hunting; the reason is usually one line.
	Error string `json:"error,omitempty"`

	startedAt  time.Time
	finishedAt time.Time
}

// collectTurnSessions reports which Team sessions ran inside one group and what
// each of them did, in first-seen order.
func collectTurnSessions(group []storage.SessionEvent, index map[string]*teamSessionInfo) []turnSessionView {
	views := make([]turnSessionView, 0, 4)
	byID := make(map[string]int)

	// Only the flow-layer events carry both ids. The agent-layer events (tool
	// calls, model responses) name the Team turn and leave the session out, so
	// an event that arrives without one is looked up here instead of being
	// filed under the Team and drawn as a second row.
	turnToSession := make(map[string]string, len(group))
	for _, event := range group {
		if event.TeamTurnID != "" && event.TeamSessionID != "" {
			turnToSession[event.TeamTurnID] = event.TeamSessionID
		}
	}
	// A Team turn that started and has not ended is a session that is still
	// running, even when the record never wrote the status update. A flow turn
	// that ended closes the Team turns it opened: the end of the flow turn is
	// the end of everything it ran, whether or not the inner end event made it
	// into the record.
	openTurns := make(map[string]map[string]bool)
	type turnOwner struct {
		session string
		flow    string
	}
	turnOwners := make(map[string]turnOwner)

	for _, event := range group {
		if event.Type == types.EventFlowTurnEnded {
			for teamTurn, owner := range turnOwners {
				if owner.flow != event.FlowTurnID {
					continue
				}
				if openTurns[owner.session] != nil {
					delete(openTurns[owner.session], teamTurn)
				}
			}
			continue
		}
		id := event.TeamSessionID
		if id == "" && event.TeamTurnID != "" {
			id = turnToSession[event.TeamTurnID]
		}
		if id == "" && event.CallTurnID != "" {
			// call_turn_id is "<team_turn_id>:<call>".
			if cut := strings.LastIndex(event.CallTurnID, ":"); cut > 0 {
				id = turnToSession[event.CallTurnID[:cut]]
			}
		}
		/* A record written before the instance id existed carries only the Team.
		 * Falling back to it keeps the tree a team-level list instead of an
		 * empty one — the work still happened, the page just cannot say which
		 * instance of the Team did it. */
		if id == "" && event.TeamID != "" {
			id = "team:" + event.TeamID
		}
		if id == "" {
			continue
		}
		position, seen := byID[id]
		if !seen {
			info := index[id]
			view := turnSessionView{ID: id, FirstSeq: event.Seq, LastSeq: event.Seq, startedAt: event.CreatedAt}
			if info != nil {
				view.Team = info.TeamID
				view.Instance = info.Instance
				view.TaskKey = info.TaskKey
				view.Lifecycle = info.Lifecycle
				view.DispatchCount = info.DispatchCount
				view.DispatchedBy = info.DispatchedBy
			}
			if view.Team == "" {
				view.Team = event.TeamID
			}
			views = append(views, view)
			position = len(views) - 1
			byID[id] = position
		}
		view := &views[position]
		if event.Seq > view.LastSeq {
			view.LastSeq = event.Seq
		}
		if event.CreatedAt.After(view.finishedAt) {
			view.finishedAt = event.CreatedAt
		}

		switch event.Type {
		case types.EventTeamTurnStarted:
			if event.TeamTurnID != "" {
				if openTurns[id] == nil {
					openTurns[id] = make(map[string]bool)
				}
				openTurns[id][event.TeamTurnID] = true
				turnOwners[event.TeamTurnID] = turnOwner{session: id, flow: event.FlowTurnID}
			}
		case types.EventTeamTurnEnded:
			delete(openTurns[id], event.TeamTurnID)

		case types.EventTeamSessionUpdated:
			if session, ok := event.Payload["team_session"].(map[string]any); ok {
				if status := stringField(session, "status"); status != "" {
					view.Status = status
				}
			}
		case types.EventToolCallStarted:
			view.ToolCalls++
		case types.EventToolCallFailed:
			view.ToolFailures++
			if view.Error == "" {
				view.Error = firstLine(stringField(event.Payload, "error"))
			}
		case types.EventSharedRecordPublished:
			if record, ok := event.Payload["record"].(map[string]any); ok {
				if name := stringField(record, "name"); name != "" && !containsString(view.Products, name) {
					view.Products = append(view.Products, name)
				}
				if view.Verdict == "" {
					view.Verdict = verdictOf(record)
				}
			}
		}
	}

	for position := range views {
		view := &views[position]
		if view.finishedAt.After(view.startedAt) {
			view.DurationMS = view.finishedAt.Sub(view.startedAt).Milliseconds()
		}
		if !view.startedAt.IsZero() {
			started := view.startedAt
			view.StartedAt = &started
		}
		if len(openTurns[view.ID]) > 0 {
			view.Status = string(types.SessionRunning)
		}
		view.Failed = view.Status == string(types.SessionFailed)
	}
	return views
}

// verdictOf reads the conclusion a report carries, when it carries one.
func verdictOf(record map[string]any) string {
	data, ok := record["data"].(map[string]any)
	if !ok {
		return ""
	}
	if verdict := stringField(data, "verdict"); verdict != "" {
		if blocking, ok := data["blocking_concerns"].(float64); ok {
			if blocking > 0 {
				return verdict + " · " + strconv.Itoa(int(blocking)) + " blocking"
			}
			return verdict + " · \u4e0d\u963b\u585e"
		}
		return verdict
	}
	if high, ok := data["high_severity_concerns"].(float64); ok {
		return strconv.Itoa(int(high)) + " high"
	}
	return ""
}

func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if cut := strings.IndexAny(text, "\r\n"); cut >= 0 {
		text = text[:cut]
	}
	if len(text) > 120 {
		text = text[:120]
	}
	return strings.TrimSpace(text)
}

func stringField(source map[string]any, key string) string {
	value, _ := source[key].(string)
	return value
}

func intField(source map[string]any, key string) int {
	switch value := source[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	default:
		return 0
	}
}
