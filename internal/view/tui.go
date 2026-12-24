package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/heron-ai/heron-engine/internal/flowtarget"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ===== Interfaces =====

// FlowRunner is the interface for running flows from the TUI
type FlowRunner interface {
	Run(ctx context.Context, input string) (*FlowResult, error)
	// RunTarget starts the turn at a named Flow binding. It is a separate method
	// rather than a parameter on Run so a runner that knows nothing about
	// targets keeps working, and so the TUI has one obvious place to call when
	// the user typed "@name".
	RunTarget(ctx context.Context, target, input string) (*FlowResult, error)
}

// FlowResult is the result returned by the flow runner
type FlowResult struct {
	Teams     []TeamOutput
	Status    types.SessionStatus
	Usage     types.TokenUsage
	SessionID string
	// PendingApprovals are the Tool calls the turn parked on. The terminal has no
	// dialog, so the display has to name them: a parked turn otherwise looks like
	// a turn that simply stopped.
	PendingApprovals []types.AgentPendingApproval
}

// TeamOutput is the display projection for one TeamTurn.
type TeamOutput struct {
	TeamID  string
	Reply   string
	Records []types.SharedRecord
	// Duration is how long the TeamTurn took (FinishedAt - StartedAt), shown in
	// the status bar so a slow turn is visible.
	Duration time.Duration
	// Calls is the per-call breakdown, ordered as the team ran them. The TUI
	// shows one message per call so the user can see which agent answered,
	// rather than only the team's aggregated reply.
	Calls []CallOutput
}

// CallOutput is one executed call inside a TeamTurn, projected for display.
type CallOutput struct {
	CallID  string
	AgentID string
	Reply   string
	// Ops summarizes the workspace operations this call performed (commands,
	// reads, writes). Rendered as one compact line each instead of letting raw
	// command output flood the transcript.
	Ops []OpOutput
}

// OpOutput is one workspace operation, projected for display.
type OpOutput struct {
	Kind     string
	Subject  string
	ExitCode int
	Failed   bool
}

// ===== Message Types =====

// MessageRole defines the role of a message in the TUI display
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleAgent     MessageRole = "agent"
	RoleSystem    MessageRole = "system"
	RoleUsage     MessageRole = "usage"
)

// scrollLines is how many transcript lines one arrow-key press (or one wheel
// notch) scrolls.
const scrollLines = 3

// DisplayMessage is a message displayed in the TUI viewport
type DisplayMessage struct {
	Role       MessageRole
	CallID     string
	Content    string
	RoundNum   int
	Timestamp  time.Time
	AgentIndex int
	// AgentName / TeamName identify who produced a RoleAgent message, shown as
	// "team › agent". Empty for user/assistant/system messages.
	AgentName string
	TeamName  string
	// Ops are the workspace operations behind a RoleAgent message, shown as a
	// compact one-line-each summary so raw command output does not flood the
	// transcript.
	Ops []OpOutput
}

// ===== Slash Commands =====

// slashCommand represents an available slash command with its description
type slashCommand struct {
	Name        string
	Description string
}

// defaultCommands returns the list of all available slash commands
var defaultCommands = []slashCommand{
	{"/help", "Show help information"},
	{"/exit", "Exit TUI"},
	{"/clear", "Clear message list"},
	{"/model", "Show current model info"},
	{"/usage", "Show token usage summary"},
	{"/flow", "Show current flow config"},
	{"/agents", "List all agents"},
	{"/welcome", "Show the full welcome banner"},
}

// GetAvailableCommands returns the list of available slash commands
func GetAvailableCommands() []slashCommand {
	return defaultCommands
}

// ===== Styles =====

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("205")).
			Padding(0, 1)

	statusBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Background(lipgloss.Color("236")).
			Padding(0, 1)

	inputStyle = lipgloss.NewStyle().
			Padding(0, 1)

	// User turns read as a distinct block: a cyan ">" gutter and a dim
	// left-accented body, so a prompt is never confused with model output.
	userMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("252")).
			Padding(0, 1)

	userGutterStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("39")).
			Bold(true)

	// Assistant turns use a green "⏺" gutter; the body itself is rendered as
	// Markdown (see renderMarkdown), which is the primary visual difference.
	assistantMsgStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("255")).
				Padding(0, 1)

	assistantGutterStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("42")).
				Bold(true)

	systemMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true).
			Align(lipgloss.Center)

	usageMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("243")).
			Padding(0, 1)

	// Workspace-operation summary styles (the compact per-tool lines).
	opStyleKind = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	opStyleDim  = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	opStyleOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	opStyleFail = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))

	// Round separator.
	separatorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))

	spinnerStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("39"))

	slashDropdownStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("255")).
				Background(lipgloss.Color("237")).
				Padding(0, 1)

	slashHighlightStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("0")).
				Background(lipgloss.Color("205")).
				Padding(0, 1)

	// Agent colors for multi-agent display
	agentHeaderStyles = []lipgloss.Style{
		lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("201")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("51")).Bold(true),
	}
)

func agentStyle(index int) lipgloss.Style {
	if index < 0 || index >= len(agentHeaderStyles) {
		return agentHeaderStyles[0]
	}
	return agentHeaderStyles[index]
}

// ===== Welcome Banner =====
//
// The welcome card is drawn by lipgloss, not by hand: an earlier hard-coded
// ASCII-art banner mis-aligned its right border because the block-drawing
// glyphs (█ ╗ ═ …) are wider than their rune count suggests and manual space
// counting cannot keep a frame straight. lipgloss.Border measures the real
// display width, so the frame is correct by construction and adapts to the
// content.

var welcomeCardStyle = lipgloss.NewStyle().
	Border(lipgloss.RoundedBorder()).
	BorderForeground(lipgloss.Color("205")).
	Padding(0, 2)

var welcomeTitleStyle = lipgloss.NewStyle().
	Bold(true).
	Foreground(lipgloss.Color("205"))

var welcomeSubtitleStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("241"))

var welcomeKeyStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("39"))

var welcomeHintStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("243"))

// ===== TUIModel =====

// TUIModel is the bubbletea model for the interactive TUI
type TUIModel struct {
	flowName   string
	modelName  string
	agentCount int
	teamCount  int
	// teams are the Flow-local binding names, so "@name" can be completed and
	// checked without asking the runtime mid-turn.
	teams []string

	viewport viewport.Model
	textarea textarea.Model
	spinner  spinner.Model

	runner FlowRunner
	ctx    context.Context

	messages   []DisplayMessage
	history    []string
	historyIdx int
	totalUsage types.TokenUsage
	roundNum   int
	sessionID  string

	// Status-bar extras, updated as turns complete.
	lastTeam     string
	lastDuration time.Duration

	running     bool
	ready       bool
	quitting    bool
	showWelcome bool

	// Slash command autocomplete
	slashMode bool
	slashCmds []slashCommand
	slashIdx  int

	width  int
	height int
}

// NewTUIModel creates a new TUI model
func NewTUIModel(flowName string, modelName string, agentCount int, teamCount int, runner FlowRunner) *TUIModel {
	ta := textarea.New()
	ta.Placeholder = "Type a message... (/help for commands, Ctrl+C to quit)"
	ta.ShowLineNumbers = false
	ta.SetHeight(3)
	ta.CharLimit = 4096
	ta.Focus()

	vp := viewport.New(80, 20)

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = spinnerStyle

	return &TUIModel{
		flowName:    flowName,
		modelName:   modelName,
		agentCount:  agentCount,
		teamCount:   teamCount,
		viewport:    vp,
		textarea:    ta,
		spinner:     sp,
		runner:      runner,
		ctx:         context.Background(),
		history:     []string{},
		historyIdx:  -1,
		showWelcome: true,
		slashCmds:   defaultCommands,
		slashIdx:    0,
	}
}

// Init initializes the model
func (m *TUIModel) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, m.spinner.Tick)
}

// Update handles messages and updates the model
func (m *TUIModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		headerHeight := 1
		statusHeight := 1
		inputHeight := 3
		contentHeight := m.height - headerHeight - statusHeight - inputHeight - 1

		if !m.ready {
			m.viewport = viewport.New(msg.Width-2, contentHeight)
			m.textarea.SetWidth(msg.Width - 4)
			m.ready = true

			if len(m.messages) > 0 {
				// History was seeded before the first size arrived (resume):
				// render it at the real width instead of the welcome banner.
				m.renderMessages()
			} else {
				m.viewport.SetContent(m.buildWelcome())
			}
			m.viewport.GotoBottom()
		} else {
			m.viewport.Width = msg.Width - 2
			m.viewport.Height = contentHeight
			m.textarea.SetWidth(msg.Width - 4)

			// Re-wrap the current content at the new width. viewport.SetContent
			// wraps to the width in effect when it is called; updating Width
			// alone leaves previously wrapped (wider) lines in place and the
			// narrower viewport then *clips* them, dropping the tail of long
			// lines. Re-running the wrap is what keeps a resize (or a terminal
			// narrower than the default 80) from truncating message text.
			if len(m.messages) > 0 {
				m.renderMessages()
			} else {
				m.viewport.SetContent(m.buildWelcome())
			}
			m.viewport.GotoBottom()
		}

	case tea.MouseMsg:
		// Wheel scrolls the transcript. Drag events arrive too (mouse tracking
		// is on so the wheel works) but are ignored: we do not implement our
		// own selection. Users select text with Shift/Option+drag, which the
		// terminal handles natively by bypassing the capture.
		// msg.Button, not the deprecated msg.Type: bubbletea fills both from
		// the same button code, and Button is what distinguishes a wheel event
		// (MouseButtonWheelUp/Down) from a click.
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.viewport.ScrollUp(scrollLines)
			return m, nil
		case tea.MouseButtonWheelDown:
			m.viewport.ScrollDown(scrollLines)
			return m, nil
		}
		return m, nil

	case tea.KeyMsg:
		if tuiDebugEnabled() {
			tuiLogf("key=%s alt=%v slashMode=%v historyLen=%d historyIdx=%d line=%d lineCount=%d value=%q",
				msg.String(), msg.Alt, m.slashMode, len(m.history), m.historyIdx,
				m.textarea.Line(), m.textarea.LineCount(), m.textarea.Value())
		}
		switch msg.Type {
		case tea.KeyCtrlC:
			m.quitting = true
			return m, tea.Quit

		case tea.KeyCtrlL:
			m.clearMessages()
			return m, nil

		case tea.KeyCtrlP:
			// Alias for ↑ (readline-style). Both recall older input.
			m.recallHistory(1)
			return m, nil

		case tea.KeyCtrlN:
			// Alias for ↓. Both move toward newer input.
			m.recallHistory(-1)
			return m, nil

		case tea.KeyUp:
			if m.slashMode {
				if m.slashIdx > 0 {
					m.slashIdx--
				}
				return m, nil
			}
			if msg.Alt {
				// Alt+↑ scrolls the transcript (REPL-safe: plain ↑ is history).
				m.viewport.ScrollUp(scrollLines)
				return m, nil
			}
			// In a multi-line input, ↑ first moves the cursor up; only once it
			// is on the first line does it recall input history — the standard
			// readline / PSReadLine behaviour. A single-line input is always on
			// line 0, so ↑ recalls immediately.
			if m.textarea.Line() > 0 {
				break
			}
			m.recallHistory(1)
			return m, nil

		case tea.KeyDown:
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 && m.slashIdx < len(filtered)-1 {
					m.slashIdx++
				}
				return m, nil
			}
			if msg.Alt {
				m.viewport.ScrollDown(scrollLines)
				return m, nil
			}
			if m.textarea.Line() < m.textarea.LineCount()-1 {
				break
			}
			m.recallHistory(-1)
			return m, nil

		case tea.KeyHome:
			m.viewport.GotoTop()
			return m, nil

		case tea.KeyEnd:
			m.viewport.GotoBottom()
			return m, nil

		case tea.KeyTab:
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 {
					m.slashIdx = (m.slashIdx + 1) % len(filtered)
					m.textarea.SetValue(filtered[m.slashIdx].Name + " ")
				}
				return m, nil
			}
			// Tab on a half-typed "@name" completes it. The names come from the
			// Flow, so this is also the answer to "what can I address here" — a
			// person should not have to guess a binding name or read the YAML.
			if prefix, candidates := m.targetCandidates(); len(candidates) > 0 {
				m.textarea.SetValue("@" + candidates[0] + " ")
				return m, nil
			} else if prefix != "" {
				return m, nil
			}

		case tea.KeyEnter:
			if m.running {
				return m, nil
			}

			// If in slash mode with active dropdown, select the highlighted command
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 && m.slashIdx >= 0 && m.slashIdx < len(filtered) {
					selected := filtered[m.slashIdx]
					m.slashMode = false
					m.slashIdx = 0
					m.textarea.SetValue("")
					cmdResult := m.handleCommand(selected.Name)
					if cmdResult.quit {
						m.quitting = true
						return m, tea.Quit
					}
					if cmdResult.message != "" {
						m.addMessage(DisplayMessage{Role: RoleSystem, Content: cmdResult.message, Timestamp: time.Now()})
					}
					m.viewport.GotoBottom()
					return m, nil
				}
			}

			input := strings.TrimSpace(m.textarea.Value())
			if input == "" {
				return m, nil
			}

			// Check for slash commands
			if strings.HasPrefix(input, "/") {
				m.slashMode = false
				m.slashIdx = 0
				cmdResult := m.handleCommand(input)
				m.textarea.SetValue("")
				if cmdResult.quit {
					m.quitting = true
					return m, tea.Quit
				}
				if cmdResult.message != "" {
					m.addMessage(DisplayMessage{Role: RoleSystem, Content: cmdResult.message, Timestamp: time.Now()})
				}
				m.viewport.GotoBottom()
				return m, nil
			}

			// "@name" aims this turn at a named Team. Only the first token counts
			// and only a bound name is accepted; anything else is ordinary text,
			// which is what keeps addresses and decorators in the body working.
			target, body, targeted := flowtarget.Cut(input)
			if targeted && !m.hasTeam(target) {
				m.addMessage(DisplayMessage{
					Role:      RoleSystem,
					Content:   fmt.Sprintf("No Team named %q. Try one of: %s", target, strings.Join(m.teams, ", ")),
					Timestamp: time.Now(),
				})
				m.textarea.SetValue("")
				return m, nil
			}

			// Add to history (persisted, so it survives a restart).
			m.history = appendHistory(m.history, input)
			m.historyIdx = -1

			// A round is one user input (and everything it triggers), so the
			// counter advances here, not per agent reply. One input can wake
			// several teams; counting replies split a single input into many
			// "rounds", which contradicted the user's model.
			m.roundNum++

			// Add user message
			m.addMessage(DisplayMessage{Role: RoleUser, Content: input, RoundNum: m.roundNum, Timestamp: time.Now()})

			m.textarea.SetValue("")
			m.running = true
			if targeted {
				return m, tea.Batch(m.spinner.Tick, m.runFlowTarget(target, body))
			}
			return m, tea.Batch(m.spinner.Tick, m.runFlow(input))
		}

	case flowResultMsg:
		m.running = false
		if msg.err != nil {
			m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Error: %v", msg.err), Timestamp: time.Now()})
		} else if msg.result == nil {
			// A runner that returns no result and no error is a programming
			// error; surface it instead of dereferencing nil.
			m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Error: flow runner returned no result", Timestamp: time.Now()})
		} else {
			if msg.result.SessionID != "" {
				m.sessionID = msg.result.SessionID
			}
			m.totalUsage.PromptTokens += msg.result.Usage.PromptTokens
			m.totalUsage.CompletionTokens += msg.result.Usage.CompletionTokens
			m.totalUsage.ReasoningTokens += msg.result.Usage.ReasoningTokens
			m.totalUsage.TotalTokens += msg.result.Usage.TotalTokens
			m.totalUsage.PromptCacheHitTokens += msg.result.Usage.PromptCacheHitTokens
			m.totalUsage.PromptCacheMissTokens += msg.result.Usage.PromptCacheMissTokens
			m.totalUsage.CacheReadInputTokens += msg.result.Usage.CacheReadInputTokens
			m.totalUsage.CacheCreationInputTokens += msg.result.Usage.CacheCreationInputTokens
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

			// A turn can end parked at an approval gate. Saying so — and saying how
			// to answer it — is the difference between "the engine is busy" and "it
			// is waiting for you": the terminal has no dialog, so the only way a
			// human can unblock the session is to be told the approval id.
			for _, pending := range msg.result.PendingApprovals {
				m.addMessage(DisplayMessage{
					Role: RoleSystem,
					Content: fmt.Sprintf(
						"Waiting for approval: %s — %s\n  approval id: %s\n  answer: POST /api/sessions/%s/approvals {\"approval_id\":%q,\"approved\":true}",
						pending.ToolName, pending.Reason, pending.RequestID, msg.result.SessionID, pending.RequestID),
					RoundNum:  m.roundNum,
					Timestamp: time.Now(),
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
		m.viewport.GotoBottom()
		return m, m.spinner.Tick

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}

	// Update textarea and track slash mode
	oldValue := m.textarea.Value()
	var taCmd tea.Cmd
	m.textarea, taCmd = m.textarea.Update(msg)
	cmds = append(cmds, taCmd)

	newValue := m.textarea.Value()
	m.updateSlashMode(newValue, oldValue)

	// Update viewport
	var vpCmd tea.Cmd
	m.viewport, vpCmd = m.viewport.Update(msg)
	cmds = append(cmds, vpCmd)

	return m, tea.Batch(cmds...)
}

// updateSlashMode checks if slash mode should be activated/deactivated
func (m *TUIModel) updateSlashMode(newValue, oldValue string) {
	if strings.HasPrefix(newValue, "/") {
		m.slashMode = true
		// Reset index when filter changes
		if oldValue != newValue {
			m.slashIdx = 0
		}
	} else {
		m.slashMode = false
		m.slashIdx = 0
	}
}

// filterCommands returns slash commands matching the current input
func (m *TUIModel) filterCommands() []slashCommand {
	input := m.textarea.Value()
	if !strings.HasPrefix(input, "/") {
		return nil
	}

	query := strings.ToLower(strings.TrimPrefix(input, "/"))
	if query == "" {
		return m.slashCmds
	}

	var filtered []slashCommand
	for _, cmd := range m.slashCmds {
		if strings.Contains(strings.ToLower(cmd.Name), query) ||
			strings.Contains(strings.ToLower(cmd.Description), query) {
			filtered = append(filtered, cmd)
		}
	}
	return filtered
}

// View renders the TUI
