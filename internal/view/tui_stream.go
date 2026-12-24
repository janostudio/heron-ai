package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// StreamEvent types mirror the JSON-RPC progress notification vocabulary, so
// both transports project the same session event the same way.
const (
	StreamEventTurnStarted   = "flow_turn_started"
	StreamEventTeamStarted   = "team_turn_started"
	StreamEventTeamCompleted = "team_turn_completed"
	StreamEventCallStarted   = "call_started"
	StreamEventCallCompleted = "call_completed"
	StreamEventAssistant     = "assistant"
	StreamEventToolUse       = "tool_use"
	StreamEventToolResult    = "tool_result"
	StreamEventStatus        = "status"
)

// StreamEvent is one display-oriented frame projected from the session event
// stream. Only the fields relevant to Type are populated.
type StreamEvent struct {
	Type       string
	SessionID  string
	FlowTurnID string
	Seq        int64

	TeamID   string
	CallID   string
	AgentID  string
	CallType string
	Round    int

	Text string

	ToolCallID string
	ToolName   string
	ToolInput  string
	ToolResult string
	ToolFailed bool
	ExitCode   int
	HasExit    bool

	Status       string
	Reply        string
	Team         string
	Intermediate bool
	Deliveries   []StreamDelivery

	Usage types.TokenUsage
}

// StreamDelivery is a turn result addressed to the user on its own, attributed
// to the Team that produced it.
type StreamDelivery struct {
	TeamID    string
	MessageID string
	Text      string
}

// StreamingRunner is the optional extension of FlowRunner that reports a
// running turn's frames while they happen and lets the terminal answer an
// approval or cancel the run. A runner that only implements FlowRunner keeps
// the one-shot result rendering.
type StreamingRunner interface {
	FlowRunner
	RunStream(ctx context.Context, in RunInput, emit func(StreamEvent)) (*FlowResult, error)
	// Follow subscribes from afterSeq and stays until the session is idle, so a
	// turn started by a message queued while another ran still reaches the TUI.
	// The returned result carries the session's pending state after following.
	Follow(ctx context.Context, afterSeq int64, emit func(StreamEvent)) (*FlowResult, error)
	Approve(ctx context.Context, approvalID string, approved bool, emit func(StreamEvent)) (*FlowResult, error)
	Cancel(ctx context.Context) error
}

type streamEventMsg struct{ ev StreamEvent }
type streamClosedMsg struct{}
type cancelResultMsg struct{ err error }

type streamCallIdentity struct {
	TeamID  string
	AgentID string
}

type streamOpRef struct {
	msg int
	op  int
}

func (m *TUIModel) waitStreamEvent(ch <-chan StreamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return streamClosedMsg{}
		}
		return streamEventMsg{ev: ev}
	}
}

// finishStreamRun closes out a streaming run once both its result and the end of
// its event channel have been seen; either may arrive first.
func (m *TUIModel) finishStreamRun() {
	if m.pendingResult == nil {
		return
	}
	msg := *m.pendingResult
	m.pendingResult = nil
	m.streamDrained = false
	m.streamCh = nil
	m.streaming = false
	m.finishRun(msg)
	m.viewport.GotoBottom()
}

// finishRun applies the result of one run to the transcript. It is shared by
// streaming and one-shot runners.
func (m *TUIModel) finishRun(msg flowResultMsg) {
	m.running = false
	m.following = false
	streamSaw := m.streamSaw
	m.streamSaw = false
	if msg.err != nil {
		hint := ""
		if strings.Contains(msg.err.Error(), "unfinished execution") {
			hint = " Run /recover to inspect or recover it."
		}
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Error: %v%s", msg.err, hint), Timestamp: time.Now()})
		return
	}
	if msg.result == nil {
		// A runner that returns no result and no error is a programming error;
		// surface it instead of dereferencing nil.
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Error: flow runner returned no result", Timestamp: time.Now()})
		return
	}
	if msg.result.SessionID != "" {
		m.sessionID = msg.result.SessionID
	}
	if msg.result.TurnID != "" {
		m.lastTurnID = msg.result.TurnID
	}
	if streamSaw {
		// The transcript already carries the streamed process; the result only
		// fills in the usage when no completed frame reported it.
		if !m.streamUsageSeen && msg.result.Usage.TotalTokens > 0 {
			m.addUsage(msg.result.Usage)
			m.addMessage(DisplayMessage{
				Role:      RoleUsage,
				Content:   fmt.Sprintf("Round %d · %d tokens this step (Total: %d)", m.roundNum, msg.result.Usage.TotalTokens, m.totalUsage.TotalTokens),
				RoundNum:  m.roundNum,
				Timestamp: time.Now(),
			})
		}
	} else {
		m.addUsage(msg.result.Usage)
		// roundNum is NOT advanced here: a round is one user input, and one
		// input can produce several flowResultMsg (one per team that runs).
		// It advances on submit instead.
		// Status-bar extras: the last team to run and its wall time.
		if n := len(msg.result.Teams); n > 0 {
			m.lastTeam = msg.result.Teams[n-1].TeamID
			var total time.Duration
			for _, team := range msg.result.Teams {
				total += team.Duration
			}
			m.lastDuration = total
		}

		for i, team := range msg.result.Teams {
			if len(team.Calls) > 0 {
				// One message per call so each reply carries its own
				// "team › agent" identity. The team's aggregated Reply is
				// just these joined together, so showing the parts loses
				// nothing and gains attribution.
				for _, call := range team.Calls {
					m.addMessage(DisplayMessage{
						Role:       RoleAgent,
						CallID:     call.CallID,
						Content:    call.Reply,
						RoundNum:   m.roundNum,
						Timestamp:  time.Now(),
						AgentIndex: i,
						AgentName:  call.AgentID,
						TeamName:   team.TeamID,
						Ops:        call.Ops,
					})
				}
				continue
			}
			m.addMessage(DisplayMessage{
				Role:       RoleAgent,
				CallID:     team.TeamID,
				Content:    team.Reply,
				RoundNum:   m.roundNum,
				Timestamp:  time.Now(),
				AgentIndex: i,
				TeamName:   team.TeamID,
			})
		}

		if msg.result.Usage.TotalTokens > 0 {
			// One round can yield several of these (one per team), so the
			// label says "step", not "Round N" — the round number alone
			// would repeat and misread as progress.
			m.addMessage(DisplayMessage{
				Role:      RoleUsage,
				Content:   fmt.Sprintf("Round %d · %d tokens this step (Total: %d)", m.roundNum, msg.result.Usage.TotalTokens, m.totalUsage.TotalTokens),
				RoundNum:  m.roundNum,
				Timestamp: time.Now(),
			})
		}
	}

	// A turn can end parked at an approval gate. Saying so — and saying how
	// to answer it — is the difference between "the engine is busy" and "it
	// is waiting for you": the terminal has no dialog, so a parked turn
	// prints the approval id and the commands that answer it.
	m.pendingApprovals = msg.result.PendingApprovals
	for _, pending := range msg.result.PendingApprovals {
		m.addMessage(DisplayMessage{
			Role:      RoleSystem,
			Content:   m.approvalHint(m.sessionID, pending),
			RoundNum:  m.roundNum,
			Timestamp: time.Now(),
		})
	}
	m.pendingInput = msg.result.PendingInput
	if card := pendingInputCard(msg.result.PendingInput); card != "" {
		m.addMessage(DisplayMessage{
			Role:      RoleSystem,
			Content:   card,
			RoundNum:  m.roundNum,
			Timestamp: time.Now(),
		})
	}
	if len(msg.result.PendingToolTasks) > 0 {
		names := make([]string, 0, len(msg.result.PendingToolTasks))
		for _, task := range msg.result.PendingToolTasks {
			names = append(names, nonEmptyOr(task.TaskID, task.CallID))
		}
		m.addMessage(DisplayMessage{
			Role:      RoleSystem,
			Content:   "Waiting for tool tasks: " + strings.Join(names, ", ") + " — run /tasks to inspect.",
			RoundNum:  m.roundNum,
			Timestamp: time.Now(),
		})
	}
}

// beginStream opens one event channel for a run and returns the command that
// waits for its frames together with the command that executes it. A run stops
// emitting before it returns, so closing the channel when the result arrives
// cannot drop a later frame.
func (m *TUIModel) beginStream(run func(emit func(StreamEvent)) (*FlowResult, error)) tea.Cmd {
	ch := make(chan StreamEvent, 128)
	m.streamCh = ch
	m.streaming = true
	m.streamSaw = false
	m.streamUsageSeen = false
	m.following = false
	m.followNoticeShown = false
	m.cancelRequested = false
	m.streamDrained = false
	m.pendingResult = nil
	m.openMsgs = map[string]int{}
	m.callIdentity = map[string]streamCallIdentity{}
	m.openOps = map[string]streamOpRef{}
	m.deliveredIDs = map[string]bool{}
	m.running = true

	emit := func(ev StreamEvent) {
		// Frames arriving after the run returned have no reader and the channel
		// may already be closed; drop them instead of blocking the runner.
		defer func() { _ = recover() }()
		select {
		case ch <- ev:
		case <-time.After(2 * time.Second):
		}
	}
	runCmd := func() tea.Msg {
		result, err := run(emit)
		// Closing from the producer side marks the end of the frame stream; the
		// consumer drains everything already buffered before this is read.
		close(ch)
		return flowResultMsg{result: result, err: err}
	}
	return tea.Batch(m.spinner.Tick, m.waitStreamEvent(ch), runCmd)
}

func (m *TUIModel) handleStreamEvent(ev StreamEvent) {
	m.streamSaw = true
	if ev.Seq > m.lastSeenSeq {
		m.lastSeenSeq = ev.Seq
	}
	switch ev.Type {
	case StreamEventTeamStarted:
		if ev.TeamID != "" {
			m.lastTeam = ev.TeamID
		}
	case StreamEventCallStarted:
		callID := ev.CallID
		if callID == "" {
			callID = ev.TeamID
		}
		if callID != "" {
			m.callIdentity[callID] = streamCallIdentity{TeamID: ev.TeamID, AgentID: ev.AgentID}
		}
	case StreamEventAssistant:
		if strings.TrimSpace(ev.Text) == "" {
			return
		}
		m.appendStreamAgentMessage(ev.CallID, ev.TeamID, ev.AgentID, ev.Text)
	case StreamEventToolUse:
		idx := m.openStreamAgentMessage(ev.CallID, ev.TeamID, ev.AgentID)
		m.messages[idx].Ops = append(m.messages[idx].Ops, OpOutput{
			Kind:    ev.ToolName,
			Subject: ev.ToolInput,
		})
		if ev.ToolCallID != "" {
			m.openOps[ev.ToolCallID] = streamOpRef{msg: idx, op: len(m.messages[idx].Ops) - 1}
		}
	case StreamEventToolResult:
		if ref, ok := m.openOps[ev.ToolCallID]; ok {
			op := &m.messages[ref.msg].Ops[ref.op]
			op.Failed = ev.ToolFailed || (ev.HasExit && ev.ExitCode != 0)
			if ev.HasExit {
				op.ExitCode = ev.ExitCode
			}
		}
	case StreamEventTeamCompleted:
		if ev.Usage.TotalTokens > 0 || ev.Usage.PromptTokens > 0 || ev.Usage.CompletionTokens > 0 {
			m.addUsage(ev.Usage)
			m.streamUsageSeen = true
		}
	case StreamEventStatus:
		m.handleTurnStatusEvent(ev)
	}
	m.renderMessages()
	m.viewport.GotoBottom()
}

func (m *TUIModel) appendStreamAgentMessage(callID, teamID, agentID, text string) int {
	if ident, ok := m.callIdentity[callID]; ok {
		if teamID == "" {
			teamID = ident.TeamID
		}
		if agentID == "" {
			agentID = ident.AgentID
		}
	}
	m.messages = append(m.messages, DisplayMessage{
		Role:      RoleAgent,
		CallID:    callID,
		Content:   text,
		RoundNum:  m.roundNum,
		Timestamp: time.Now(),
		TeamName:  teamID,
		AgentName: agentID,
	})
	idx := len(m.messages) - 1
	if callID != "" {
		m.openMsgs[callID] = idx
	}
	return idx
}

// openStreamAgentMessage returns the message new tool lines attach to, creating
// one when a round called tools without emitting a text frame first.
func (m *TUIModel) openStreamAgentMessage(callID, teamID, agentID string) int {
	if callID != "" {
		if idx, ok := m.openMsgs[callID]; ok && idx < len(m.messages) {
			return idx
		}
	}
	return m.appendStreamAgentMessage(callID, teamID, agentID, "")
}

func (m *TUIModel) handleTurnStatusEvent(ev StreamEvent) {
	if ev.Intermediate {
		m.following = true
		if !m.followNoticeShown {
			m.followNoticeShown = true
			m.messages = append(m.messages, DisplayMessage{
				Role:      RoleSystem,
				Content:   "Work continues in the background — waiting for the answer…",
				RoundNum:  m.roundNum,
				Timestamp: time.Now(),
			})
		}
	}
	if reply := strings.TrimSpace(ev.Reply); reply != "" && !m.streamReplyShown(reply) {
		m.messages = append(m.messages, DisplayMessage{
			Role:      RoleAssistant,
			Content:   reply,
			RoundNum:  m.roundNum,
			Timestamp: time.Now(),
		})
	}
	for _, delivery := range ev.Deliveries {
		if delivery.MessageID != "" && m.deliveredIDs[delivery.MessageID] {
			continue
		}
		if delivery.MessageID != "" {
			m.deliveredIDs[delivery.MessageID] = true
		}
		if strings.TrimSpace(delivery.Text) == "" {
			continue
		}
		m.messages = append(m.messages, DisplayMessage{
			Role:      RoleAgent,
			CallID:    delivery.MessageID,
			Content:   delivery.Text,
			RoundNum:  m.roundNum,
			Timestamp: time.Now(),
			TeamName:  delivery.TeamID,
		})
	}
}

// streamReplyShown reports whether reply is already on screen as a streamed
// agent message: the final answer is the last hop's own text, so printing it a
// second time only repeats what the reader just saw.
func (m *TUIModel) streamReplyShown(reply string) bool {
	for i := len(m.messages) - 1; i >= 0; i-- {
		msg := m.messages[i]
		if msg.RoundNum != m.roundNum {
			return false
		}
		if msg.Role == RoleAgent {
			return strings.TrimSpace(msg.Content) == reply
		}
	}
	return false
}

func (m *TUIModel) addUsage(u types.TokenUsage) {
	m.totalUsage.PromptTokens += u.PromptTokens
	m.totalUsage.CompletionTokens += u.CompletionTokens
	m.totalUsage.ReasoningTokens += u.ReasoningTokens
	m.totalUsage.TotalTokens += u.TotalTokens
	m.totalUsage.PromptCacheHitTokens += u.PromptCacheHitTokens
	m.totalUsage.PromptCacheMissTokens += u.PromptCacheMissTokens
	m.totalUsage.CacheReadInputTokens += u.CacheReadInputTokens
	m.totalUsage.CacheCreationInputTokens += u.CacheCreationInputTokens
}

func (m *TUIModel) cancelRun(runner StreamingRunner) tea.Cmd {
	return func() tea.Msg {
		return cancelResultMsg{err: runner.Cancel(context.Background())}
	}
}

func (m *TUIModel) approvalHint(sessionID string, pending types.AgentPendingApproval) string {
	return fmt.Sprintf(
		"Waiting for approval: %s — %s\n  approval id: %s\n  answer: /approve %s  or  /deny %s\n  or POST /api/sessions/%s/approvals {\"approval_id\":%q,\"approved\":true} on a --serve instance",
		pending.ToolName, pending.Reason, pending.RequestID, pending.RequestID, pending.RequestID, sessionID, pending.RequestID)
}
