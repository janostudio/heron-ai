package view

import (
	"fmt"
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
		return commandResult{quit: true}

	case "/help":
		return commandResult{message: `Available commands:
  /help    - Show this help
  /exit    - Exit TUI
  /clear   - Clear message list
  /model   - Show current model info
  /usage   - Show token usage summary
  /flow    - Show current flow config
  /agents  - List all agents
  /teams   - List Teams this session can address with @name
  /welcome - Show full welcome banner

Keyboard shortcuts:
  Enter        - Send message
  Up/Down      - Previous / next input history (Ctrl+P/Ctrl+N also work)
  Alt+Up/Down  - Scroll transcript one line
  Home/End     - Jump to top / bottom
  Ctrl+L       - Clear screen
  Ctrl+C       - Exit

Mouse:
  Wheel         - Scroll transcript
  Shift/Option  - Hold while dragging to select text, then copy as usual
                  (the TUI captures the mouse for wheel scrolling, so a plain
                  drag does not select)`}

	case "/clear":
		m.clearMessages()
		return commandResult{message: "Messages cleared."}

	case "/model":
		return commandResult{message: fmt.Sprintf("Model: %s", m.modelName)}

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

	case "/welcome":
		m.showWelcome = true
		m.clearMessages()
		welcome := m.buildWelcome()
		m.viewport.SetContent(welcome)
		return commandResult{message: "Welcome banner restored!"}

	default:
		return commandResult{message: fmt.Sprintf("Unknown command: %s. Type /help for available commands.", cmd)}
	}
}

type flowResultMsg struct {
	result *FlowResult
	err    error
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
