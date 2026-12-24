package view

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func (m *TUIModel) handleCommand(input string) commandResult {
	parts := strings.Fields(input)
	if len(parts) == 0 {
		return commandResult{}
	}

	cmd := parts[0]
	switch cmd {
	case "/exit", "/quit":
		m.saveDraft()
		return commandResult{quit: true}

	case "/help":
		return commandResult{message: `Available commands:
  /help     - Show this help
  /exit     - Exit TUI
  /clear    - Clear message list
  /model    - Show models, /model <name> sets the default model
  /usage    - Show token usage summary
  /flow     - Show current flow config
  /agents   - List all agents
  /teams    - List Teams this session can address with @name
  /approve  - Approve the pending approval (optional: /approve <approval id>)
  /deny     - Deny the pending approval (optional: /deny <approval id>)
  /mouse    - Toggle mouse capture (on: wheel scrolls; off: drag selects text)
  /sessions - List sessions
  /switch   - Switch session: /switch <n|id>
  /new      - Start a new conversation
  /recall   - Take back the latest user turn
  /recover  - Recover an interrupted execution
  /tasks    - List or close isolated tasks: /tasks [close <task_key>]
  /tree     - Print the session execution tree
  /trace    - Print turn timing
  /fold     - Fold or expand process details
  /find     - Jump to the next match: /find <text>
  /answers  - Jump to the next answer
  /open     - Preview a file: /open <path>
  /attach   - Attach a file to the next message: /attach <path>
  /drop     - Clear pending attachments
  /config   - Show the running configuration summary
  /cron     - List or toggle cron schedules: /cron [on|off <id>]
  /knowledge - Show the knowledge summary
  /welcome  - Show full welcome banner

Keyboard shortcuts:
  Enter        - Send message (while a turn runs: steer it or queue for the next)
  Up/Down      - Previous / next input history (Ctrl+P/Ctrl+N also work)
  Alt+Up/Down  - Scroll transcript one line
  Home/End     - Jump to top / bottom
  Ctrl+L       - Clear screen
  Ctrl+C       - Cancel the running turn; when idle, exit

Mouse:
  Drag          - Select text (capture is off at start)
  /mouse        - Turn mouse capture on so the wheel scrolls the transcript
  Shift/Option  - While capture is on, hold while dragging to select text`}

	case "/clear":
		m.clearMessages()
		return commandResult{message: "Messages cleared."}

	case "/usage":
		return commandResult{message: fmt.Sprintf("Token usage - Prompt: %d, Completion: %d, Total: %d",
			m.totalUsage.PromptTokens, m.totalUsage.CompletionTokens, m.totalUsage.TotalTokens)}

	case "/flow":
		return commandResult{message: fmt.Sprintf("Current flow: %s", m.flowName)}

	case "/agents":
		return commandResult{message: fmt.Sprintf("Agents: %d, Teams: %d", m.agentCount, m.teamCount)}

	case "/teams":
		if len(m.teams) == 0 {
			return commandResult{message: "This flow binds no Teams."}
		}
		return commandResult{message: "Teams you can address with @name:\n  " + strings.Join(m.teams, "\n  ")}

	case "/approve", "/deny":
		approved := cmd == "/approve"
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), cmd))
		if id == "" {
			if len(m.pendingApprovals) == 0 {
				return commandResult{message: "No pending approval."}
			}
			if len(m.pendingApprovals) > 1 {
				return commandResult{message: fmt.Sprintf("%d approvals are pending; pass the id: %s <approval id>", len(m.pendingApprovals), cmd)}
			}
			id = m.pendingApprovals[0].RequestID
		}
		if m.running {
			return commandResult{message: "A turn is already running; wait for it or cancel it with Ctrl+C first."}
		}
		if _, ok := m.runner.(StreamingRunner); !ok {
			flag := "--approve"
			if !approved {
				flag = "--deny"
			}
			return commandResult{message: fmt.Sprintf("This runner cannot answer approvals; use `heron %s %s --session %s` instead", flag, id, m.sessionID)}
		}
		return commandResult{approve: &approveRequest{approvalID: id, approved: approved}}

	case "/mouse":
		m.mouseCaptured = !m.mouseCaptured
		if m.mouseCaptured {
			return commandResult{
				message: "Mouse capture on — the wheel scrolls the transcript; hold Shift (Option on some terminals) while dragging to select text. Run /mouse to turn capture off again.",
				cmd:     tea.EnableMouseCellMotion,
			}
		}
		return commandResult{
			message: "Mouse capture off — drag to select text; run /mouse to enable wheel scrolling.",
			cmd:     tea.DisableMouse,
		}

	case "/welcome":
		m.showWelcome = true
		m.clearMessages()
		welcome := m.buildWelcome()
		m.viewport.SetContent(welcome)
		return commandResult{message: "Welcome banner restored!"}

	case "/sessions":
		if m.controller() == nil {
			return commandResult{message: "This runner has no session list."}
		}
		return commandResult{cmd: m.requestSessions()}

	case "/switch":
		if m.running {
			return commandResult{message: "A turn is running; cancel it before switching sessions."}
		}
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/switch"))
		if arg == "" {
			return commandResult{message: "Usage: /switch <n|session id>  (list them with /sessions)"}
		}
		if index, err := strconv.Atoi(arg); err == nil {
			return commandResult{cmd: m.switchToIndex(index)}
		}
		if m.controller() == nil {
			return commandResult{message: "This runner cannot switch sessions."}
		}
		return commandResult{cmd: m.openSession(arg)}

	case "/new":
		if m.running {
			return commandResult{message: "A turn is running; cancel it before starting a new conversation."}
		}
		if m.controller() == nil {
			return commandResult{message: "This runner cannot start a session."}
		}
		return commandResult{cmd: m.newSession()}

	case "/recall":
		if m.running {
			return commandResult{message: "A turn is running; cancel it before recalling."}
		}
		if m.controller() == nil {
			return commandResult{message: "This runner cannot recall turns."}
		}
		if strings.TrimSpace(m.lastTurnID) == "" {
			return commandResult{message: "Nothing to recall yet in this view."}
		}
		return commandResult{cmd: m.recallCmd()}

	case "/recover":
		if m.running {
			return commandResult{message: "A turn is running; cancel it before recovering."}
		}
		if m.controller() == nil {
			return commandResult{message: "This runner cannot recover executions."}
		}
		return commandResult{cmd: m.requestRecover()}

	case "/tasks":
		if m.controller() == nil {
			return commandResult{message: "This runner cannot list tasks."}
		}
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/tasks"))
		if strings.HasPrefix(arg, "close ") {
			key := strings.TrimSpace(strings.TrimPrefix(arg, "close "))
			if key == "" {
				return commandResult{message: "Usage: /tasks close <task_key>"}
			}
			return commandResult{cmd: m.closeTask(key)}
		}
		return commandResult{cmd: m.requestTaskList()}

	case "/tree":
		if m.controller() == nil {
			return commandResult{message: "This runner cannot read the event log."}
		}
		return commandResult{cmd: m.requestTree()}

	case "/trace":
		if m.controller() == nil {
			return commandResult{message: "This runner cannot read the event log."}
		}
		return commandResult{cmd: m.requestTrace()}

	case "/fold":
		m.toggleFold()
		return commandResult{}

	case "/find":
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/find"))
		if arg == "" {
			return commandResult{message: "Usage: /find <text>"}
		}
		hint := m.findNext(arg)
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: hint, Timestamp: time.Now()})
		return commandResult{keepScroll: true}

	case "/answers":
		hint := m.jumpToNextAnswer()
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: hint, Timestamp: time.Now()})
		return commandResult{keepScroll: true}

	case "/open":
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/open"))
		if arg == "" {
			return commandResult{message: "Usage: /open <path>"}
		}
		return commandResult{message: m.previewFile(arg)}

	case "/attach":
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/attach"))
		if arg == "" {
			if len(m.attachPaths) == 0 {
				return commandResult{message: "No attachments pending. Usage: /attach <path>"}
			}
			return commandResult{message: "Pending attachments: " + strings.Join(m.attachPaths, ", ") + "  (/drop clears them)"}
		}
		return commandResult{message: m.addAttachment(arg)}

	case "/drop":
		if len(m.attachPaths) == 0 {
			return commandResult{message: "No attachments pending."}
		}
		m.attachPaths = nil
		return commandResult{message: "Attachments cleared."}

	case "/model":
		if m.controller() == nil {
			return commandResult{message: fmt.Sprintf("Model: %s", m.modelName)}
		}
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/model"))
		current, names := m.controller().Models()
		if arg == "" {
			return commandResult{message: fmt.Sprintf("Default model: %s\nModels: %s\nUse /model <name> to change it.", current, strings.Join(names, ", "))}
		}
		if len(names) > 0 && !containsStringFold(names, arg) {
			return commandResult{message: fmt.Sprintf("Model %q is not registered. Available: %s", arg, strings.Join(names, ", "))}
		}
		return commandResult{cmd: m.requestSwitchModel(arg)}

	case "/config":
		return commandResult{message: m.requestConfig()}

	case "/cron":
		if m.controller() == nil {
			return commandResult{message: "This runner cannot manage cron schedules."}
		}
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "/cron"))
		fields := strings.Fields(arg)
		if len(fields) == 0 {
			return commandResult{cmd: m.requestCronList()}
		}
		if len(fields) == 2 && (fields[0] == "on" || fields[0] == "off") {
			return commandResult{cmd: m.setCronEnabled(fields[1], fields[0] == "on")}
		}
		return commandResult{message: "Usage: /cron [on|off <id>]"}

	case "/knowledge":
		if m.controller() == nil {
			return commandResult{message: "This runner cannot read the knowledge base."}
		}
		return commandResult{cmd: m.requestKnowledge()}

	default:
		return commandResult{message: fmt.Sprintf("Unknown command: %s. Type /help for available commands.", cmd)}
	}
}

type flowResultMsg struct {
	result *FlowResult
	err    error
}

// approveRequest is what /approve and /deny return to the event loop, which
// starts the streaming resume because handleCommand cannot return a command.
type approveRequest struct {
	approvalID string
	approved   bool
}

func (m *TUIModel) startApprovalStream(cmdResult commandResult) (tea.Cmd, bool) {
	if cmdResult.approve == nil {
		return nil, false
	}
	runner, ok := m.runner.(StreamingRunner)
	if !ok {
		return nil, false
	}
	request := *cmdResult.approve
	return m.beginStream(func(emit func(StreamEvent)) (*FlowResult, error) {
		return runner.Approve(m.ctx, request.approvalID, request.approved, emit)
	}), true
}

func (m *TUIModel) runFlow(input string) tea.Cmd {
	return func() tea.Msg {
		result, err := m.runner.Run(m.ctx, input)
		return flowResultMsg{result: result, err: err}
	}
}

func (m *TUIModel) runFlowTarget(target, input string) tea.Cmd {
	return func() tea.Msg {
		result, err := m.runner.RunTarget(m.ctx, target, input)
		return flowResultMsg{result: result, err: err}
	}
}

// targetCandidates reads the input as a half-typed "@name" and returns the
// prefix plus the Team names that match it.
//
// It only answers while the token is still being typed: once there is a space the
// person is writing a message, and a hint there would sit on screen through the
// whole sentence.
func (m *TUIModel) targetCandidates() (string, []string) {
	value := strings.TrimSpace(m.textarea.Value())
	if !strings.HasPrefix(value, "@") || strings.ContainsAny(value, " \n\t") {
		return "", nil
	}
	prefix := value[1:]
	matches := make([]string, 0, len(m.teams))
	for _, team := range m.teams {
		if strings.HasPrefix(team, prefix) {
			matches = append(matches, team)
		}
	}
	if len(matches) == 0 {
		return prefix, nil
	}
	return prefix, matches
}

func (m *TUIModel) hasTeam(name string) bool {
	for _, team := range m.teams {
		if team == name {
			return true
		}
	}
	return false
}

// ===== Public Test Helpers =====

// GetMessages returns the current message list
func (m *TUIModel) GetMessages() []DisplayMessage { return m.messages }

// SetTeams seeds the addressable Team names. It is set by the entry point
// rather than passed to the constructor so that building a model in a test
// stays a two-line affair.
func (m *TUIModel) SetTeams(teams []string) { m.teams = append([]string(nil), teams...) }

// SetSessionID seeds the session id shown on exit. It is used when the TUI is
// launched directly into an existing session (heron --list → pick → resume),
// where no flowResultMsg has run yet to record the id.
func (m *TUIModel) SetSessionID(id string) { m.sessionID = id }

// LoadHistory loads persisted input history into the model. It is called by the
// entry point (not the constructor) so that constructing a model has no
// filesystem side effects — tests build models freely.
func (m *TUIModel) LoadHistory() {
	m.history = loadHistory()
	m.historyIdx = -1
}

// HistoryTurn is one prior user input and the replies it produced, preloaded
// into the viewport when a session is resumed so the user sees the conversation
// the model already remembers — with each reply's team/agent identity intact.
type HistoryTurn struct {
	Input    string
	Messages []HistoryMessage
	Usage    types.TokenUsage
}

// HistoryMessage is one reply inside a HistoryTurn, carrying its origin.
type HistoryMessage struct {
	TeamID  string
	CallID  string
	AgentID string
	Reply   string
	Ops     []OpOutput
}

// historyMessages projects a turn's replies into RoleAgent messages carrying
// their team/agent identity, matching how live replies are rendered.
func historyMessages(msgs []HistoryMessage, round int) []DisplayMessage {
	out := make([]DisplayMessage, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, DisplayMessage{
			Role:      RoleAgent,
			CallID:    m.CallID,
			Content:   m.Reply,
			RoundNum:  round,
			Timestamp: time.Now(),
			AgentName: m.AgentID,
			TeamName:  m.TeamID,
			Ops:       m.Ops,
		})
	}
	return out
}

// SeedHistory replaces the welcome banner with a session's prior turns and
// scrolls to the bottom. It is a no-op for an empty history, so a fresh session
// keeps the welcome screen.
func (m *TUIModel) SeedHistory(turns []HistoryTurn) {
	if len(turns) == 0 {
		return
	}
	m.showWelcome = false
	m.messages = nil
	for i, turn := range turns {
		round := i + 1
		if strings.TrimSpace(turn.Input) != "" {
			m.messages = append(m.messages, DisplayMessage{
				Role:      RoleUser,
				Content:   turn.Input,
				RoundNum:  round,
				Timestamp: time.Now(),
			})
		}
		m.messages = append(m.messages, historyMessages(turn.Messages, round)...)
		// Restore the session's historical token spend so the header reads as a
		// session total, not just this run.
		m.totalUsage.PromptTokens += turn.Usage.PromptTokens
		m.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
		m.totalUsage.ReasoningTokens += turn.Usage.ReasoningTokens
		m.totalUsage.TotalTokens += turn.Usage.TotalTokens
		m.totalUsage.PromptCacheHitTokens += turn.Usage.PromptCacheHitTokens
		m.totalUsage.PromptCacheMissTokens += turn.Usage.PromptCacheMissTokens
		m.totalUsage.CacheReadInputTokens += turn.Usage.CacheReadInputTokens
		m.totalUsage.CacheCreationInputTokens += turn.Usage.CacheCreationInputTokens
	}
	m.roundNum = len(turns)
	if m.ready {
		m.renderMessages()
		m.viewport.GotoBottom()
	}
}

// GetSlashCommands returns the available slash commands
func (m *TUIModel) GetSlashCommands() []slashCommand { return m.slashCmds }

// IsSlashMode returns whether slash autocomplete mode is active
func (m *TUIModel) IsSlashMode() bool { return m.slashMode }

// GetSlashIdx returns the currently selected index in the slash dropdown
func (m *TUIModel) GetSlashIdx() int { return m.slashIdx }

// GetTotalUsage returns the accumulated token usage
func (m *TUIModel) GetTotalUsage() types.TokenUsage { return m.totalUsage }

// IsRunning returns whether a flow is currently running
func (m *TUIModel) IsRunning() bool { return m.running }

// IsShowWelcome returns whether the welcome banner is currently shown
func (m *TUIModel) IsShowWelcome() bool { return m.showWelcome }

// GetHistory returns the input history
func (m *TUIModel) GetHistory() []string { return m.history }
