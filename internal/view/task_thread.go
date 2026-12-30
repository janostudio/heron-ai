package view

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Task states reported by the sidebar list and the record header. They are
// derived from the last turn of every instance; "closed" is a separate flag
// because closing an instance says nothing about how its work ended.
const (
	taskStateRunning     = "running"
	taskStateWaiting     = "waiting"
	taskStateDone        = "done"
	taskStateFailed      = "failed"
	taskStateCancelled   = "cancelled"
	taskStateInterrupted = "interrupted"
)

// taskSummaryView counts the tasks of one session by state. The parts always
// add up to Total: a task has exactly one state.
type taskSummaryView struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Waiting     int `json:"waiting"`
	Done        int `json:"done"`
	Failed      int `json:"failed"`
	Cancelled   int `json:"cancelled"`
	Interrupted int `json:"interrupted"`
}

// taskView is one task in the sidebar: a task_key of isolated instances, folded
// into one row.
type taskView struct {
	TaskKey       string     `json:"task_key"`
	ParentTaskKey string     `json:"parent_task_key,omitempty"`
	Title         string     `json:"title,omitempty"`
	State         string     `json:"state"`
	Closed        bool       `json:"closed,omitempty"`
	Team          string     `json:"team,omitempty"`
	Teams         []string   `json:"teams,omitempty"`
	InstanceCount int        `json:"instance_count"`
	DispatchCount int        `json:"dispatch_count,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
	LatestSeq     int64      `json:"latest_seq,omitempty"`
	Conclusion    string     `json:"conclusion,omitempty"`
}

// sidebarTasksView is the answer of the task endpoint's sidebar view.
type sidebarTasksView struct {
	SessionID string          `json:"session_id"`
	Summary   taskSummaryView `json:"summary"`
	Tasks     []taskView      `json:"tasks"`
}

// recordTaskView travels with a task-scoped record page: the row the sidebar
// would draw, plus the instances and question turns the page was filtered to.
type recordTaskView struct {
	taskView
	Instances          []string `json:"instances,omitempty"`
	TurnRoots          []string `json:"turn_roots,omitempty"`
	OtherTasksInThread int      `json:"other_tasks_in_thread,omitempty"`
}

// instanceThreadState is one instance's latest turn facts, read off the event
// stream. The facts survive a close: only the stop reason tells done from
// failed.
type instanceThreadState struct {
	id         string
	team       string
	status     string
	closed     bool
	running    bool
	awaiting   string
	stopReason string
	goal       string
	conclusion string
	lastSeq    int64
}

// taskThread is one task_key and everything the view needs about it: its
// instances, the turns they executed, the user questions they answered, and the
// folded state.
type taskThread struct {
	key         string
	instances   []string
	instanceSet map[string]bool
	teams       []string
	flowTurns   map[string]bool
	flowOrder   []string
	// otherFlowTurns are the flow turns another task's instances ran: their
	// flow-level events belong to that task, not to this thread's questions.
	otherFlowTurns map[string]bool
	roots          map[string]bool
	rootList       []string
	states         map[string]*instanceThreadState

	state         string
	parent        string
	closed        bool
	team          string
	title         string
	conclusion    string
	dispatchCount int
	latestSeq     int64
	updatedAt     time.Time
}

// buildTaskThreads folds the event stream of one session into its tasks.
// Every field comes from a TeamSession record or a Team turn event, so a
// restarted process reproduces the same rows without a second store.
func buildTaskThreads(facts *eval.SessionFacts) map[string]*taskThread {
	threads := make(map[string]*taskThread)
	if facts == nil {
		return threads
	}
	sessions := indexTeamSessions(facts.Events)
	instThread := make(map[string]*taskThread)
	for id, info := range sessions {
		if info.TaskKey == "" || info.Lifecycle == string(types.TeamLifecycleShared) {
			continue
		}
		thread := threads[info.TaskKey]
		if thread == nil {
			thread = &taskThread{
				key:         info.TaskKey,
				instanceSet: make(map[string]bool),
				flowTurns:   make(map[string]bool),
				roots:       make(map[string]bool),
				states:      make(map[string]*instanceThreadState),
			}
			threads[info.TaskKey] = thread
		}
		thread.instances = append(thread.instances, id)
		thread.instanceSet[id] = true
		instThread[id] = thread
	}
	if len(threads) == 0 {
		return threads
	}

	turnSession := teamTurnSessionIndex(facts.Events)
	// Team turns that started and have not ended, keyed by their flow turn:
	// a flow turn that ends closes the turns it opened even when the inner
	// end event never made it into the record.
	openTurns := make(map[string]string)
	for _, event := range facts.Events {
		sessionID := event.TeamSessionID
		if sessionID == "" && event.TeamTurnID != "" {
			sessionID = turnSession[event.TeamTurnID]
		}
		if thread := instThread[sessionID]; thread != nil {
			state := thread.states[sessionID]
			if state == nil {
				state = &instanceThreadState{id: sessionID}
				thread.states[sessionID] = state
			}
			if event.Seq > state.lastSeq {
				state.lastSeq = event.Seq
			}
			if event.FlowTurnID != "" && !thread.flowTurns[event.FlowTurnID] {
				thread.flowTurns[event.FlowTurnID] = true
				thread.flowOrder = append(thread.flowOrder, event.FlowTurnID)
			}
			switch event.Type {
			case types.EventTeamTurnStarted:
				state.running = true
				if state.goal == "" {
					if input := strings.TrimSpace(stringField(event.Payload, "input")); input != "" {
						state.goal = input
					}
				}
				if event.TeamTurnID != "" && event.FlowTurnID != "" {
					openTurns[event.TeamTurnID] = event.FlowTurnID
				}
			case types.EventTeamTurnEnded:
				state.running = false
				state.awaiting = stringField(event.Payload, "awaiting")
				if stop := stringField(event.Payload, "stop_reason"); stop != "" {
					state.stopReason = stop
				}
				if reply := teamReplyOf(event.Payload); reply != "" {
					state.conclusion = reply
				}
				delete(openTurns, event.TeamTurnID)
			}
		}
		if event.Type == types.EventFlowTurnEnded {
			for teamTurn, flowTurn := range openTurns {
				if flowTurn != event.FlowTurnID {
					continue
				}
				if owner := instThread[turnSession[teamTurn]]; owner != nil {
					if state := owner.states[turnSession[teamTurn]]; state != nil {
						state.running = false
					}
				}
				delete(openTurns, teamTurn)
			}
		}
	}

	roots := turnRoots(facts)
	for _, thread := range threads {
		thread.fold(sessions, roots, threads)
	}
	clearTaskParentCycles(threads)
	/* Record which flow turns belong to another task, so a shared question's
	 * sibling tasks do not leak their own ask/answer into this thread. */
	turnOwners := make(map[string]*taskThread)
	for _, thread := range threads {
		for flowTurn := range thread.flowTurns {
			turnOwners[flowTurn] = thread
		}
	}
	for _, thread := range threads {
		others := make(map[string]bool)
		for flowTurn, owner := range turnOwners {
			if owner != thread {
				others[flowTurn] = true
			}
		}
		thread.otherFlowTurns = others
	}
	/* A message written from a task view goes to the entry Team with a
	 * reply_task block naming the task; that question belongs to the thread
	 * too, so the message and its answer show up where they were written. */
	for taskKey, replyRoots := range replyTaskRoots(facts, roots) {
		thread := threads[taskKey]
		if thread == nil {
			continue
		}
		for _, root := range replyRoots {
			if thread.roots[root] {
				continue
			}
			thread.roots[root] = true
			thread.rootList = append(thread.rootList, root)
		}
	}
	/* A dispatch prompt often opens with the caller's boilerplate ("read-only
	 * analysis task"); the user's own question is what the row is about. */
	questions := make(map[string]string, len(facts.FlowTurns))
	for _, turn := range facts.FlowTurns {
		if input := strings.TrimSpace(turn.Input); input != "" {
			questions[turn.FlowTurnID] = input
		}
	}
	for _, thread := range threads {
		for _, root := range thread.rootList {
			if question := questions[root]; question != "" {
				thread.title = firstLineRunes(question)
				break
			}
		}
	}
	return threads
}

// fold turns the per-instance facts into the task-level row.
func (t *taskThread) fold(sessions map[string]*teamSessionInfo, roots map[string]string, threads map[string]*taskThread) {
	sort.SliceStable(t.instances, func(i, j int) bool {
		left, right := sessions[t.instances[i]], sessions[t.instances[j]]
		if left == nil || right == nil {
			return t.instances[i] < t.instances[j]
		}
		if !left.CreatedAt.Equal(right.CreatedAt) {
			return left.CreatedAt.Before(right.CreatedAt)
		}
		return t.instances[i] < t.instances[j]
	})

	// The first instance dispatched by another task names the parent. An
	// instance dispatched by the shared entry (no task_key) or by a session
	// outside this view does not; later instances are still read.
	for _, id := range t.instances {
		info := sessions[id]
		if info == nil || info.DispatchedBy == "" {
			continue
		}
		parent := sessions[info.DispatchedBy]
		if parent == nil || parent.TaskKey == "" || parent.TaskKey == t.key || threads[parent.TaskKey] == nil {
			continue
		}
		t.parent = parent.TaskKey
		break
	}

	seenTeam := make(map[string]bool)
	allClosed := true
	running, waiting := false, false
	var latest, latestConclusion, openTarget *instanceThreadState
	for _, id := range t.instances {
		info := sessions[id]
		state := t.states[id]
		if state == nil {
			state = &instanceThreadState{id: id}
			t.states[id] = state
		}
		if info != nil {
			state.team = info.TeamID
			state.status = info.Status
			state.closed = info.Closed || info.Status == string(types.SessionClosed)
			t.dispatchCount += info.DispatchCount
			if info.UpdatedAt.After(t.updatedAt) {
				t.updatedAt = info.UpdatedAt
			}
			if info.TeamID != "" && !seenTeam[info.TeamID] {
				seenTeam[info.TeamID] = true
				t.teams = append(t.teams, info.TeamID)
			}
		}
		if !state.closed {
			allClosed = false
		}
		if state.lastSeq > t.latestSeq {
			t.latestSeq = state.lastSeq
		}
		switch instanceTaskState(state) {
		case taskStateRunning:
			running = true
		case taskStateWaiting:
			waiting = true
		}
		if latest == nil || state.lastSeq > latest.lastSeq {
			latest = state
		}
		if latestConclusion == nil || (state.conclusion != "" && state.lastSeq >= latestConclusion.lastSeq) {
			if state.conclusion != "" {
				latestConclusion = state
			}
		}
		if state.team != "" && !state.closed && (openTarget == nil || state.lastSeq > openTarget.lastSeq) {
			openTarget = state
		}
		if t.title == "" && state.goal != "" {
			t.title = firstLineRunes(state.goal)
		}
	}
	t.closed = allClosed
	switch {
	case running:
		t.state = taskStateRunning
	case waiting:
		t.state = taskStateWaiting
	case latest != nil:
		t.state = instanceTaskState(latest)
	default:
		t.state = taskStateDone
	}
	target := openTarget
	if target == nil {
		for _, id := range t.instances {
			state := t.states[id]
			if state.team != "" && (target == nil || state.lastSeq > target.lastSeq) {
				target = state
			}
		}
	}
	if target != nil {
		t.team = target.team
	}
	if latestConclusion != nil {
		t.conclusion = conclusionLine(latestConclusion.conclusion)
	}

	for _, flowTurn := range t.flowOrder {
		root := roots[flowTurn]
		if root == "" {
			root = flowTurn
		}
		if !t.roots[root] {
			t.roots[root] = true
			t.rootList = append(t.rootList, root)
		}
	}
}

// clearTaskParentCycles drops the parent link of every task on a dispatch
// cycle, so a cyclic record still renders every task as a root.
func clearTaskParentCycles(threads map[string]*taskThread) {
	var onCycle []string
	for _, thread := range threads {
		seen := make(map[string]bool)
		for key := thread.key; ; {
			if seen[key] {
				if key == thread.key {
					onCycle = append(onCycle, thread.key)
				}
				break
			}
			seen[key] = true
			current := threads[key]
			if current == nil || current.parent == "" {
				break
			}
			key = current.parent
		}
	}
	for _, key := range onCycle {
		threads[key].parent = ""
	}
}

// instanceTaskState answers how one instance's latest turn ended. A turn that
// is still open is running; awaiting=user is waiting; the rest is the stop
// reason, with the session status as the fallback for records that carry no
// turn-level reason.
func instanceTaskState(state *instanceThreadState) string {
	if state.running {
		return taskStateRunning
	}
	switch types.TurnAwaiting(state.awaiting) {
	case types.AwaitingUser:
		return taskStateWaiting
	case types.AwaitingTool, types.AwaitingApproval:
		return taskStateRunning
	}
	switch types.TurnStopReason(state.stopReason) {
	case types.StopFailed:
		return taskStateFailed
	case types.StopCancelled:
		return taskStateCancelled
	case types.StopEndTurn, types.StopMaxRounds, types.StopMaxToolCalls, types.StopMaxTokens, types.StopRefusal:
		return taskStateDone
	}
	switch types.SessionStatus(state.status) {
	case types.SessionFailed:
		return taskStateFailed
	case types.SessionCancelled:
		return taskStateCancelled
	case types.SessionInterrupted:
		return taskStateInterrupted
	case types.SessionRunning, types.SessionWaitingTool, types.SessionWaitingApproval:
		return taskStateRunning
	}
	return taskStateDone
}

func taskStateRank(state string) int {
	switch state {
	case taskStateRunning:
		return 0
	case taskStateWaiting:
		return 1
	case taskStateFailed, taskStateInterrupted, taskStateCancelled:
		return 2
	}
	return 3
}

func (t *taskThread) view() taskView {
	view := taskView{
		TaskKey:       t.key,
		ParentTaskKey: t.parent,
		Title:         t.title,
		State:         t.state,
		Closed:        t.closed,
		Team:          t.team,
		Teams:         append([]string(nil), t.teams...),
		InstanceCount: len(t.instances),
		DispatchCount: t.dispatchCount,
		LatestSeq:     t.latestSeq,
		Conclusion:    t.conclusion,
	}
	if !t.updatedAt.IsZero() {
		updated := t.updatedAt
		view.UpdatedAt = &updated
	}
	return view
}

// sidebarTasksViewOf is the sidebar list: tasks ordered by urgency first and
// recency second, with the state counts beside them.
func sidebarTasksViewOf(facts *eval.SessionFacts) sidebarTasksView {
	return sidebarTasksViewWithInterrupted(facts, nil)
}

// sidebarTasksViewWithInterrupted folds the recovery answer into the task rows:
// a task whose open turn was left unfinished by an interrupted process is not
// running, so the rail must not read "running" while the session row says
// interrupted.
func sidebarTasksViewWithInterrupted(facts *eval.SessionFacts, interrupted []types.InterruptedExecution) sidebarTasksView {
	threads := buildTaskThreads(facts)
	markInterruptedThreads(threads, interrupted)
	views := make([]taskView, 0, len(threads))
	for _, thread := range threads {
		views = append(views, thread.view())
	}
	sort.SliceStable(views, func(i, j int) bool {
		left, right := taskStateRank(views[i].State), taskStateRank(views[j].State)
		if left != right {
			return left < right
		}
		if views[i].LatestSeq != views[j].LatestSeq {
			return views[i].LatestSeq > views[j].LatestSeq
		}
		return views[i].TaskKey < views[j].TaskKey
	})
	summary := taskSummaryView{Total: len(views)}
	for _, view := range views {
		switch view.State {
		case taskStateRunning:
			summary.Running++
		case taskStateWaiting:
			summary.Waiting++
		case taskStateFailed:
			summary.Failed++
		case taskStateCancelled:
			summary.Cancelled++
		case taskStateInterrupted:
			summary.Interrupted++
		default:
			summary.Done++
		}
	}
	return sidebarTasksView{SessionID: facts.FlowSessionID, Summary: summary, Tasks: views}
}

func markInterruptedThreads(threads map[string]*taskThread, interrupted []types.InterruptedExecution) {
	if len(interrupted) == 0 {
		return
	}
	instances := make(map[string]bool, len(interrupted))
	flowTurns := make(map[string]bool, len(interrupted))
	for _, item := range interrupted {
		if item.TeamSessionID != "" {
			instances[item.TeamSessionID] = true
		}
		if item.FlowTurnID != "" {
			flowTurns[item.FlowTurnID] = true
		}
	}
	for _, thread := range threads {
		if thread.state != taskStateRunning {
			continue
		}
		hit := false
		for _, id := range thread.instances {
			if instances[id] {
				hit = true
				break
			}
		}
		if !hit {
			for turnID := range thread.flowTurns {
				if flowTurns[turnID] {
					hit = true
					break
				}
			}
		}
		if hit {
			thread.state = taskStateInterrupted
		}
	}
}

// recordTaskViewOf builds the header of a task-scoped record page.
func recordTaskViewOf(threads map[string]*taskThread, taskKey string) recordTaskView {
	thread := threads[taskKey]
	if thread == nil {
		return recordTaskView{}
	}
	view := recordTaskView{
		taskView:  thread.view(),
		Instances: append([]string(nil), thread.instances...),
		TurnRoots: append([]string(nil), thread.rootList...),
	}
	for otherKey, other := range threads {
		if otherKey == taskKey {
			continue
		}
		for root := range other.roots {
			if thread.roots[root] {
				view.OtherTasksInThread++
				break
			}
		}
	}
	return view
}

// keepsEvent reports whether one event of a question group belongs to this
// task's thread: the instance's own events, everything that ran inside the
// task's own flow turns (the agent layer names the turn, not the session), and
// the flow-level ask/answer events of every turn in the thread's questions.
// The final answer can sit on a later turn of the same question (a wake-up or
// tool turn the entry Team ran after the task reported back); keying the rule
// on one turn id dropped exactly that answer.
func (t *taskThread) keepsEvent(event storage.SessionEvent, _ string) bool {
	if t.instanceSet[event.TeamSessionID] {
		return true
	}
	if t.flowTurns[event.FlowTurnID] {
		return true
	}
	if event.TeamSessionID == "" {
		switch event.Type {
		case types.EventFlowTurnStarted, types.EventFlowTurnEnded, types.EventUserInputInjected:
			return !t.otherFlowTurns[event.FlowTurnID]
		}
	}
	return false
}

// replyTaskRoots finds the questions that were sent as replies to a task: each
// FlowTurn started from the web composer's task view carries the task key in
// its reply_task context block. It returns the question root each of those
// turns belongs to, keyed by task.
func replyTaskRoots(facts *eval.SessionFacts, roots map[string]string) map[string][]string {
	out := make(map[string][]string)
	if facts == nil {
		return out
	}
	for _, event := range facts.Events {
		if event.Type != types.EventFlowTurnStarted {
			continue
		}
		turn, ok := flowTurnOfEvent(event.Payload)
		if !ok || len(turn.ContextBlocks) == 0 {
			continue
		}
		id := turn.ID
		if id == "" {
			id = event.FlowTurnID
		}
		if id == "" {
			continue
		}
		root := roots[id]
		if root == "" {
			root = id
		}
		for _, block := range turn.ContextBlocks {
			if block.Kind != types.ContextBlockReplyTask || block.ID == "" {
				continue
			}
			out[block.ID] = append(out[block.ID], root)
		}
	}
	return out
}

// flowTurnOfEvent reads the FlowTurn a turn-started event carries. The payload
// can hold the typed struct (in memory) or a generic map (after JSONL).
func flowTurnOfEvent(payload map[string]any) (types.FlowTurn, bool) {
	var turn types.FlowTurn
	raw, ok := payload["turn"]
	if !ok || raw == nil {
		return turn, false
	}
	if typed, ok := raw.(types.FlowTurn); ok {
		return typed, true
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return turn, false
	}
	if err := json.Unmarshal(encoded, &turn); err != nil {
		return turn, false
	}
	return turn, true
}

// filterGroupsForTask keeps the question groups this task answered and strips
// the events of other tasks (and of the shared entry) out of them.
func filterGroupsForTask(groups []*turnPage, thread *taskThread) []*turnPage {
	kept := make([]*turnPage, 0, len(groups))
	for _, group := range groups {
		if !thread.roots[group.root] {
			continue
		}
		events := make([]storage.SessionEvent, 0, len(group.events))
		for _, event := range group.events {
			if thread.keepsEvent(event, group.root) {
				events = append(events, event)
			}
		}
		if len(events) == 0 {
			continue
		}
		kept = append(kept, &turnPage{
			root:   group.root,
			events: events,
			first:  events[0].Seq,
			last:   events[len(events)-1].Seq,
		})
	}
	return kept
}

// filterSessionEventsForTask keeps the session-level notices that name this
// task (the routed message, the mailbox message waiting for it).
func filterSessionEventsForTask(sessionEvents []storage.SessionEvent, thread *taskThread) []storage.SessionEvent {
	kept := make([]storage.SessionEvent, 0, 4)
	for _, event := range sessionEvents {
		if eventTaskKey(event.Payload) == thread.key {
			kept = append(kept, event)
		}
	}
	return kept
}

// eventTaskKey reads the task a session-level notice names. A routed message
// carries it at the top level; a mailbox message nests it in its payload.
func eventTaskKey(payload map[string]any) string {
	if key := stringField(payload, "task_key"); key != "" {
		return key
	}
	message, _ := payload["message"].(map[string]any)
	if message == nil {
		return ""
	}
	inner, _ := message["payload"].(map[string]any)
	return stringField(inner, "task_key")
}

// taskScopedFacts narrows the session facts to what the task thread spent and
// ran: the header counters of a task page must describe the task, not the
// conversation around it.
func taskScopedFacts(facts *eval.SessionFacts, thread *taskThread, groups []*turnPage, sessionEvents []storage.SessionEvent) *eval.SessionFacts {
	scoped := *facts
	turns := make([]eval.FlowTurnFact, 0, len(thread.flowTurns))
	for _, turn := range facts.FlowTurns {
		if thread.flowTurns[turn.FlowTurnID] {
			turns = append(turns, turn)
		}
	}
	scoped.FlowTurns = turns
	events := make([]storage.SessionEvent, 0, 64)
	for _, group := range groups {
		events = append(events, group.events...)
	}
	events = append(events, sessionEvents...)
	sort.SliceStable(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	scoped.Events = events
	return &scoped
}

// conclusionLine picks the first readable line out of an agent's reply: the
// text often opens with control markers ("@decision") or markdown headings
// that say nothing on their own, while the sentence after them is the answer.
func conclusionLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*- "))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "@") {
			rest := strings.TrimSpace(strings.TrimLeft(trimmed, "@"))
			if cut := strings.IndexAny(rest, " \t"); cut > 0 {
				if sentence := strings.TrimSpace(rest[cut+1:]); sentence != "" {
					return firstLineRunes(sentence)
				}
			}
			continue
		}
		return firstLineRunes(trimmed)
	}
	return firstLineRunes(text)
}

// firstLineRunes is the first line of a text, cut at 120 runes. A byte cut
// would split a multi-byte character and put a replacement glyph on the row.
func firstLineRunes(text string) string {
	text = strings.TrimSpace(text)
	if cut := strings.IndexAny(text, "\r\n"); cut >= 0 {
		text = text[:cut]
	}
	if runes := []rune(text); len(runes) > 120 {
		text = string(runes[:120])
	}
	return strings.TrimSpace(text)
}

// teamReplyOf reads the reply text a Team turn ended with, wherever the
// record put the result.
func teamReplyOf(payload map[string]any) string {
	raw, ok := payload["team_result"].(map[string]any)
	if !ok {
		container, _ := payload["result"].(map[string]any)
		if container == nil {
			return ""
		}
		raw, ok = container["team_result"].(map[string]any)
		if !ok {
			return ""
		}
	}
	return strings.TrimSpace(stringField(raw, "reply"))
}

// writeSidebarTasks answers GET /api/sessions/{id}/tasks?view=sidebar with the
// session's tasks folded by task_key. It reads the same event facts the record
// page does, so the task list and the task view can never disagree.
func (h *Handler) writeSidebarTasks(w http.ResponseWriter, r *http.Request, sessionID string) {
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
		writeReadError(w, about("session", sessionID, err), "task list for session "+strconv.Quote(sessionID))
		return
	}
	if len(facts.Events) == 0 {
		http.Error(w, "session "+strconv.Quote(sessionID)+" not found", http.StatusNotFound)
		return
	}
	_, interrupted := h.headRecovery(r, sessionID)
	writeJSON(w, sidebarTasksViewWithInterrupted(facts, interrupted))
}
