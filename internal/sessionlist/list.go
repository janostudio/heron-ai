// Package sessionlist reads the on-disk session tree under
// .agents/data/sessions/ into a flat, display-ready list. It powers the
// `heron --list` command: enumerate FlowSessions, show a one-line summary of
// each, and let the user pick one to resume.
//
// It deliberately does not go through storage.Replay: that reader returns an
// error on a malformed line, and a single corrupt line must not hide a whole
// session from the list. Here bad lines are skipped and the rest of the
// session is still summarized.
package sessionlist

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// SessionsDir is the workspace-relative directory holding one subdirectory per
// FlowSession.
const SessionsDir = ".agents/data/sessions"

// TitleMaxRunes bounds the display title taken from the first user input.
const TitleMaxRunes = 60

// ArchiveMarker is the file whose presence marks a session as archived. A
// marker rather than an event keeps the transcript untouched and makes the
// state trivially reversible.
const ArchiveMarker = "archived"

// Session is one row of the list.
type Session struct {
	ID        string
	Title     string
	Turns     int
	Tokens    int64
	UpdatedAt time.Time
	// Source / SourceRef 是会话的归属信息：Source 形如 "im:wecom:a9479f3c"，
	// SourceRef 是来源侧的会话标识。空表示旧会话或未标注的入口。
	Source    string
	SourceRef string
	// State is what the row has to say about the session: still executing,
	// waiting for a person, or at rest.
	//
	// Derived from the last session.turn.* event rather than session.status:
	// flow.jsonl leaves the last session.updated at "running" and never rewrites
	// it, so the status alone says nothing. It used to be a bool that treated
	// "awaiting is set" as active — but every turn ends with an awaiting value
	// ("user" is the ordinary one), so every session read as active forever.
	State SessionState
	// Archived keeps a session out of the main list without deleting anything:
	// the marker sits beside the transcript, and the page can still open the
	// session by URL.
	Archived bool
	// LatestSeq is the last event the flow log holds. A reader that only wants
	// what happens next starts here: subscribing from zero would replay the whole
	// transcript into a channel sized for it.
	LatestSeq int64
}

// SessionState is the three states a list row distinguishes.
type SessionState string

const (
	// StateRunning: a turn is executing, or stopped waiting for a tool result.
	StateRunning SessionState = "running"
	// StateWaiting: the turn is paused for a person — an approval, or a question
	// only they can answer.
	StateWaiting SessionState = "waiting"
	// StateInterrupted: a turn was started and the process that ran it is gone.
	// Told apart from StateRunning because the row's advice differs: one is
	// "wait", the other is "resume or drop it".
	StateInterrupted SessionState = "interrupted"
	// StateDone: the turn is over and nothing is pending.
	StateDone SessionState = "done"
)

// List enumerates the sessions under dir. A missing directory is not an error:
// it yields an empty list so a fresh workspace reports "no sessions" rather
// than failing. Individual unreadable or malformed sessions are skipped.
func List(fs storage.FileStore, dir string) ([]Session, error) {
	return list(fs, dir, listOptions{})
}

// ReadOne summarizes a single session directory. It is the per-session form of
// List for callers that already know which session changed and do not need to
// walk the rest of the workspace.
func ReadOne(fs storage.FileStore, dir, id string) (Session, bool) {
	if err := storage.ValidatePathSegment("session id", id); err != nil {
		return Session{}, false
	}
	sessionDir := dir + "/" + id
	if !fs.Exists(sessionDir+"/flow.jsonl") && !fs.Exists(sessionDir+"/flow.jsonl"+storage.PackedSuffix) {
		return Session{}, false
	}
	return readSession(fs, id, sessionDir)
}

// ListActive is List without the archived sessions, and without reading them:
// the archive is a place conversations go when nothing is waiting on them, so
// restoring wake-ups should not parse their transcripts to find that out.
func ListActive(fs storage.FileStore, dir string) ([]Session, error) {
	return list(fs, dir, listOptions{skipArchived: true})
}

// ListPending is ListActive narrowed to the sessions that could still owe work:
// one that is running, waiting for a person, or left unfinished by a previous
// process. Startup only has to look at those; everything else is history that
// will be read when someone opens it.
func ListPending(fs storage.FileStore, dir string) ([]Session, error) {
	return list(fs, dir, listOptions{skipArchived: true, pendingOnly: true})
}

type listOptions struct {
	skipArchived bool
	pendingOnly  bool
}

func list(fs storage.FileStore, dir string, opts listOptions) ([]Session, error) {
	indexMu.Lock()
	defer indexMu.Unlock()

	top, err := fs.List(dir)
	if err != nil {
		return nil, err
	}

	// What the previous call summarized, keyed by session id. A session whose
	// flow log has not grown since is served from here: parsing every transcript
	// on every request is what made the list cost the whole history.
	cached := readIndex(fs)
	sizer, _ := fs.(storage.FileReaderAt)

	// Each session is an independent directory, and a transcript can be
	// hundreds of megabytes in total. Read them concurrently: one after another
	// made the list cost the sum of every transcript, which is why opening the
	// page waited on the whole workspace. The bound keeps a large tree from
	// turning into a thousand open files.
	const readers = 8
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		work = make(chan string)
	)
	sessions := make([]Session, 0, len(top))
	var entries []indexEntry
	dirty := false
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range work {
				sessionDir := dir + "/" + name
				// An archived conversation is never written to again, so its
				// summary cannot go stale: the index already answers for it and
				// neither the marker nor the log has to be looked at. The archive
				// endpoint keeps that entry current.
				if entry, ok := cached[name]; ok && entry.Archived {
					if opts.skipArchived {
						continue
					}
					mu.Lock()
					sessions = append(sessions, entry.session())
					entries = append(entries, entry)
					mu.Unlock()
					continue
				}
				// List returns files and directories alike; a session is a
				// directory, which is exactly a name that itself lists
				// successfully with at least one child. A plain file lists to an
				// empty result, so require the child marker explicitly.
				children, childErr := fs.List(sessionDir)
				if childErr != nil || len(children) == 0 {
					continue
				}
				var flowSize int64 = -1
				if sizer != nil {
					if size, sizeErr := sizer.Size(sessionDir + "/flow.jsonl"); sizeErr == nil {
						flowSize = size
					}
				}
				archived := fs.Exists(sessionDir + "/" + ArchiveMarker)
				if opts.skipArchived && archived {
					continue
				}
				if opts.pendingOnly {
					// The state is part of the cached summary, so a session that
					// was at rest last time and has not grown still reads as at
					// rest here.
					if entry, ok := cached[name]; ok && flowSize >= 0 && entry.FlowSize == flowSize &&
						!pendingState(SessionState(entry.State)) {
						continue
					}
				}
				if entry, ok := cached[name]; ok && flowSize >= 0 && entry.FlowSize == flowSize {
					// The log has not grown, so the summary still holds. Archiving
					// only changes the marker, so that one field is refreshed.
					if entry.Archived != archived {
						entry.Archived = archived
						mu.Lock()
						dirty = true
						mu.Unlock()
					}
					mu.Lock()
					sessions = append(sessions, entry.session())
					entries = append(entries, entry)
					mu.Unlock()
					continue
				}
				session, ok := readSession(fs, name, sessionDir)
				if !ok {
					continue
				}
				if opts.pendingOnly && !pendingState(session.State) {
					// Summarized but not owed anything: skipped without being
					// read again, and kept out of the index write below by
					// not being collected.
					entry := entryOf(session, flowSize)
					mu.Lock()
					entries = append(entries, entry)
					mu.Unlock()
					continue
				}
				entry := entryOf(session, flowSize)
				mu.Lock()
				sessions = append(sessions, session)
				entries = append(entries, entry)
				dirty = true
				mu.Unlock()
			}
		}()
	}
	for _, name := range top {
		work <- name
	}
	close(work)
	wg.Wait()

	// Written only when something was re-summarized, and never by a filtered
	// list: what it did not read must not be dropped from the index.
	if !opts.skipArchived && (dirty || len(entries) != len(cached)) {
		writeIndex(fs, entries)
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
	})
	return sessions, nil
}

// readSession summarizes one session directory. It reports ok=false only when
// the session yields nothing usable at all (no flow.jsonl).
// pendingState reports whether a session in this state could still owe work to
// somebody: a turn that is executing, a person who has not answered, or a
// previous process that stopped mid-turn.
func pendingState(state SessionState) bool {
	return state == StateRunning || state == StateWaiting || state == StateInterrupted
}

func readSession(fs storage.FileStore, id, dir string) (Session, bool) {
	flowEvents, err := readEvents(fs, dir+"/flow.jsonl")
	if err != nil {
		return Session{}, false
	}

	session := Session{ID: id}
	var sessionUpdatedAt time.Time
	var lastTurnEvent string
	var sessionStatus types.SessionStatus
	var lastTurnAwaiting string
	titleSet := false
	// An unanswered question survives the turn that asked it: the Flow turn ends
	// awaiting the user, while the Agent turn that owns the question is idle with
	// pending input. Without this the row would read "at rest" over an open form.
	questionPending := false
	// A recalled turn stops counting: its input must not become the row's title,
	// and its turn must not be counted. The marker is read from flow.jsonl, which
	// is where the recall event is written.
	recalled := recalledTurns(flowEvents)

	for _, event := range flowEvents {
		if event.Seq > session.LatestSeq {
			session.LatestSeq = event.Seq
		}
		if !event.CreatedAt.IsZero() {
			session.UpdatedAt = event.CreatedAt
		}
		// A recalled turn happened — it keeps the timestamp — but it no longer
		// counts: its input must not become the row's title and its turn must not
		// be counted. The marker is read from flow.jsonl, where a recall writes it.
		if recalled[event.FlowTurnID] {
			continue
		}
		switch event.Type {
		case types.EventFlowSessionCreated, types.EventFlowSessionUpdated:
			// payload.session carries the session's own updated_at and, once someone
			// renamed the conversation, its title.
			var wrapper struct {
				Session types.FlowSession `json:"session"`
			}
			if json.Unmarshal(event.Payload, &wrapper) == nil {
				if !wrapper.Session.UpdatedAt.IsZero() {
					sessionUpdatedAt = wrapper.Session.UpdatedAt
				}
				if status := wrapper.Session.Status; status != "" {
					sessionStatus = status
				}
				if source := strings.TrimSpace(wrapper.Session.Source); source != "" {
					session.Source = source
					session.SourceRef = strings.TrimSpace(wrapper.Session.SourceRef)
				}
				if title := strings.TrimSpace(wrapper.Session.Title); title != "" {
					session.Title = truncateTitle(title)
					titleSet = true
				}
			}
		case types.EventFlowTurnStarted:
			// The row shows how many times the user spoke. A dispatch to a
			// downstream Team and the continuation after a tool result are also
			// FlowTurns, but they are the engine's own steps.
			var started struct {
				Input string         `json:"input"`
				Turn  types.FlowTurn `json:"turn"`
			}
			origin := ""
			if json.Unmarshal(event.Payload, &started) == nil {
				origin = started.Turn.Origin
			}
			if origin == "" || origin == "user" {
				session.Turns++
			}
			if !titleSet && strings.TrimSpace(started.Input) != "" {
				session.Title = truncateTitle(started.Input)
				titleSet = true
			}
			lastTurnEvent = event.Type
		case types.EventFlowTurnEnded:
			lastTurnEvent = event.Type
			var ended struct {
				Awaiting string `json:"awaiting"`
			}
			if json.Unmarshal(event.Payload, &ended) == nil {
				lastTurnAwaiting = ended.Awaiting
			}
		case types.EventAgentTurnWaitingInput:
			var idle struct {
				CallResult struct {
					Status     string `json:"status"`
					Checkpoint struct {
						PendingInput any `json:"pending_input"`
					} `json:"checkpoint"`
				} `json:"call_result"`
			}
			if json.Unmarshal(event.Payload, &idle) == nil {
				questionPending = idle.CallResult.Status == "waiting_input" &&
					idle.CallResult.Checkpoint.PendingInput != nil
			}
		}
	}

	// Prefer the session's own updated_at when it is newer than the last event
	// header (both track the same clock, but the session field is the contract).
	if sessionUpdatedAt.After(session.UpdatedAt) {
		session.UpdatedAt = sessionUpdatedAt
	}
	session.State = sessionStateOf(lastTurnEvent, lastTurnAwaiting, questionPending, sessionStatus)

	session.Tokens = sumTeamTokens(fs, dir+"/team.jsonl")
	session.Archived = fs.Exists(dir + "/" + ArchiveMarker)
	return session, true
}

// sumTeamTokens totals the token usage recorded on session.agent_turn.completed events.
// The usage lives at payload.call_result.usage, and CallResult decodes it
// directly so the wire contract has one definition rather than a hand-rolled
// path here.
func sumTeamTokens(fs storage.FileStore, path string) int64 {
	events, err := readEvents(fs, path)
	if err != nil {
		return 0
	}
	var total int64
	for _, event := range events {
		if event.Type != types.EventAgentTurnCompleted {
			continue
		}
		var wrapper struct {
			CallResult types.CallResult `json:"call_result"`
		}
		if json.Unmarshal(event.Payload, &wrapper) != nil {
			continue
		}
		total += int64(wrapper.CallResult.Usage.TotalTokens)
	}
	return total
}

// event is the subset of the on-disk event envelope this package needs.
//
// Payload stays raw. A session's bytes are mostly message bodies inside events
// this package ignores, and decoding every payload into map[string]any made
// listing a workspace cost a full parse of every transcript — the summary needs
// four event types, so it decodes four shapes and skips the rest.
type event struct {
	Seq        int64           `json:"seq"`
	Type       string          `json:"type"`
	FlowTurnID string          `json:"flow_turn_id"`
	CreatedAt  time.Time       `json:"created_at"`
	Payload    json.RawMessage `json:"payload"`
}

// readEvents parses a jsonl file, skipping blank and malformed lines. A missing
// file returns an empty slice, not an error, so a session with no team.jsonl
// still lists.
//
// An archived conversation keeps its log compressed, and its row still needs a
// title and a turn count: the packed copy is read here rather than reported as
// an empty conversation.
func readEvents(fs storage.FileStore, path string) ([]event, error) {
	data, err := fs.Read(path)
	if err != nil {
		if err != storage.ErrNotFound {
			return nil, err
		}
		packed, packedErr := storage.Unpack(fs, path+storage.PackedSuffix)
		if packedErr != nil {
			return nil, nil
		}
		data = packed
	}

	var events []event
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue // a corrupt line must not hide the session
		}
		events = append(events, ev)
	}
	return events, nil
}

func truncateTitle(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	runes := []rune(s)
	if len(runes) <= TitleMaxRunes {
		return s
	}
	return string(runes[:TitleMaxRunes]) + "…"
}

// sessionStateOf answers the only question the row asks. A turn with no terminal
// event, or one that ended waiting for a tool, is still the engine's business;
// an approval or an open question is the reader's; anything else is at rest.
func sessionStateOf(lastTurnEvent, awaiting string, questionPending bool, status types.SessionStatus) SessionState {
	if lastTurnEvent == types.EventFlowTurnStarted {
		/* A turn that was started and never ended reads as running — and after a
		 * restart that is exactly wrong: nobody is running it. The startup
		 * reconcile writes interrupted into the session, which is what lets this
		 * row say "resume it" instead of "wait". */
		if status == types.SessionInterrupted {
			return StateInterrupted
		}
		return StateRunning
	}
	if lastTurnEvent != types.EventFlowTurnEnded {
		return StateDone
	}
	switch awaiting {
	case string(types.AwaitingTool):
		return StateRunning
	case string(types.AwaitingApproval):
		return StateWaiting
	}
	if questionPending {
		return StateWaiting
	}
	return StateDone
}

// recalledTurns is the set of turns a session has recalled.
//
// The list derives its own answer instead of importing the agent package: this
// package is the cheap path (flow.jsonl only), and pulling the conversation
// replay in for one payload field would make every row pay for the whole
// engine.
func recalledTurns(events []event) map[string]bool {
	out := make(map[string]bool)
	for _, item := range events {
		if item.Type != types.EventTurnRecalled {
			continue
		}
		if item.FlowTurnID != "" {
			out[item.FlowTurnID] = true
		}
		var payload struct {
			FlowTurnIDs []string `json:"flow_turn_ids"`
		}
		if json.Unmarshal(item.Payload, &payload) != nil {
			continue
		}
		for _, id := range payload.FlowTurnIDs {
			if id != "" {
				out[id] = true
			}
		}
	}
	return out
}
